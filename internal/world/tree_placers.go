package world

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// Tree placement through the region. Every loop bound, draw and test below was read
// from javap -p -c output against versions/26.1.2/server-26.1.2.jar for TreeFeature,
// FoliagePlacer, TrunkPlacer, StraightTrunkPlacer, GiantTrunkPlacer,
// BlobFoliagePlacer, PineFoliagePlacer, SpruceFoliagePlacer, MegaPineFoliagePlacer
// and FancyFoliagePlacer; nothing here is reconstructed from what trees.go used to
// do. The header of a method in that dump is the only argument list that counts:
// createFoliage's trailing (foliageHeight, foliageRadius, offset) trio is easy to
// read backwards, and doing so shortens or lengthens a canopy by the difference
// between those two numbers.
//
// It replaces trees.go, which hand-wrote a trunk-and-blob approximation and got
// three things wrong in three different ways: it clipped canopies to x,z in [2,13)
// so a tree could never cross a chunk border (vanilla has no border test -
// TreeFeature.doPlace writes wherever it likes and WorldGenRegion only refuses
// beyond ChunkStep.blockStateWriteRadius, 1 chunk for FEATURES, which
// decorationRegion.setBlock already enforces); it wrote dirt under every trunk
// unconditionally (vanilla asks below_trunk_provider, which leaves the block alone
// when it is in cannot_replace_below_tree_trunk); and it drew positions from
// count+2*nextIntN(16) instead of the placed feature's modifier chain.
//
// Draw ordering is the reason this file must be exact rather than close. Both row
// loops use integer division on a value that can go negative, which Java truncates
// toward zero and Go also truncates toward zero - so that agrees - but a rejected
// cell must not consume a provider draw, and the clay chain showed repeatedly that
// one changed draw count moves every later position in the chunk.

// drawFreeCell marks a cell whose processing must not consume a draw, because
// vanilla refuses it before reaching any provider: a persistent leaf, or a position
// that fails the placer's own skip test.
//
// The rule that a rejected cell is free is what keeps a tree's later positions - and
// therefore every later feature in the chunk - stable. It is easy to break by
// sampling a provider to find out whether the result would fit, and every breakage
// shows up far away from where it was introduced.
type drawFreeCell int

const (
	cellIsPlaceable drawFreeCell = iota
	cellIsPersistentLeaf
	cellIsSkippedByPlacer
)

// treePlacement is one recorded cell of TreeDecorator.Context, tagged so a decorator
// that has to look at logs can ignore leaves without a second world query.
type treePlacement struct {
	x, y, z int
	isLog   bool
	isRoot  bool
	draw    drawFreeCell
}

// treePlacer holds one tree: the region, the RNG, the parsed config, and the two
// heights sampled before any block is written.
type treePlacer struct {
	r      *decorationRegion
	set    *worldgen.FeatureSet
	random worldgen.RandomSource
	config worldgen.TreeFeatureConfig
	tags   *treeFeatureCache

	// placements records what this tree wrote, in write order. TreeDecorator.Context
	// rebuilds its logs and leaves lists from exactly this, and both AlterGround-
	// Decorator and BeehiveDecorator read y values out of the lists.
	placements    []treePlacement
	decorations   []pos3
	attachments   []trunkAttachment
	fancyCoords   []fancyFoliageCoord
	leafPositions map[[3]int]bool
	isFallenTree  bool

	// Cached compiled state providers and per-tree placer parameters.
	trunkProv         *compiledStateProvider
	foliageProv       *compiledStateProvider
	belowTrunkProv    *compiledStateProvider
	growThroughTbl    *[totalBlockStates]bool
	growThroughLoaded bool
	cherryWideBottom  float32
	cherryCornerHole  float32
	cherryHolesLoaded bool

	// trunkHeight, foliageHeight and foliageRadius are sampled in that order by
	// TreeFeature.doPlace; the per-attachment offset comes after them, drawn once
	// per FoliageAttachment by FoliagePlacer's public createFoliage wrapper.
	//
	// doPlace passes them down as createFoliage(level, setter, random, config,
	// height, attachment, foliageHeight, foliageRadius, offset), so a placer body
	// reads the row count from foliageHeight and the width from foliageRadius - not
	// the other way round, which is how this file first had them.
	trunkHeight        int
	foliageHeight      int
	foliageRadius      int
	heightAboveFoliage int // doPlace's (trunkHeight - foliageHeight), the foliageRadius argument
}

var treePlacerPool = sync.Pool{
	New: func() any {
		return &treePlacer{
			placements:  make([]treePlacement, 0, 256),
			decorations: make([]pos3, 0, 32),
			attachments: make([]trunkAttachment, 0, 16),
			fancyCoords: make([]fancyFoliageCoord, 0, 16),
		}
	},
}

func acquireTreePlacer(r *decorationRegion, set *worldgen.FeatureSet, random worldgen.RandomSource, config worldgen.TreeFeatureConfig) *treePlacer {
	p := treePlacerPool.Get().(*treePlacer)
	p.r = r
	p.set = set
	p.random = random
	p.config = config
	p.tags = getTreeFeatureCache(set)
	p.placements = p.placements[:0]
	p.decorations = p.decorations[:0]
	p.attachments = p.attachments[:0]
	p.fancyCoords = p.fancyCoords[:0]
	if p.leafPositions != nil {
		clear(p.leafPositions)
	}
	p.isFallenTree = false
	p.trunkProv = nil
	p.foliageProv = nil
	p.belowTrunkProv = nil
	p.growThroughTbl = nil
	p.growThroughLoaded = false
	p.cherryWideBottom = 0
	p.cherryCornerHole = 0
	p.cherryHolesLoaded = false
	p.trunkHeight = 0
	p.foliageHeight = 0
	p.foliageRadius = 0
	p.heightAboveFoliage = 0
	return p
}

func releaseTreePlacer(p *treePlacer) {
	if cap(p.placements) > 4096 {
		p.placements = make([]treePlacement, 0, 256)
	} else {
		p.placements = p.placements[:0]
	}
	if cap(p.decorations) > 1024 {
		p.decorations = make([]pos3, 0, 32)
	} else {
		p.decorations = p.decorations[:0]
	}
	if cap(p.attachments) > 256 {
		p.attachments = make([]trunkAttachment, 0, 16)
	} else {
		p.attachments = p.attachments[:0]
	}
	if cap(p.fancyCoords) > 256 {
		p.fancyCoords = make([]fancyFoliageCoord, 0, 16)
	} else {
		p.fancyCoords = p.fancyCoords[:0]
	}
	if len(p.leafPositions) > 1024 {
		p.leafPositions = nil
	} else if p.leafPositions != nil {
		clear(p.leafPositions)
	}
	p.r = nil
	p.set = nil
	p.random = nil
	p.config = worldgen.TreeFeatureConfig{}
	p.tags = nil
	p.trunkProv = nil
	p.foliageProv = nil
	p.belowTrunkProv = nil
	p.growThroughTbl = nil
	treePlacerPool.Put(p)
}

func (t *treePlacer) ensureTags() *treeFeatureCache {
	if t.tags == nil {
		t.tags = getTreeFeatureCache(t.set)
	}
	return t.tags
}

// sampleHeights performs doPlace's sampling preamble, in doPlace's order, before a
// single block is written.
func (t *treePlacer) sampleHeights() error {
	height, err := t.trunkHeightFromPlacer()
	if err != nil {
		return err
	}
	t.trunkHeight = height

	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer", "minecraft:fancy_foliage_placer",
		"minecraft:bush_foliage_placer", "minecraft:jungle_foliage_placer":
		// BlobFoliagePlacer.foliageHeight returns its int field without drawing, and
		// FancyFoliagePlacer, BushFoliagePlacer, and MegaJungleFoliagePlacer follow suit.
		h, ok := t.config.FoliagePlacer.Scalar("height")
		if !ok {
			return fmt.Errorf("world: %s has no scalar height", t.config.FoliagePlacer.Type)
		}
		t.foliageHeight = h
	case "minecraft:pine_foliage_placer", "minecraft:cherry_foliage_placer":
		// PineFoliagePlacer and CherryFoliagePlacer sample their height provider.
		h, err := t.foliageProviderSample("height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:random_spread_foliage_placer":
		h, err := t.foliageProviderSample("foliage_height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:spruce_foliage_placer":
		// Math.max(4, trunkHeight - trunk_height.sample(random)): one draw, and the
		// 4 floors the value, not the draw.
		h, err := t.foliageProviderSample("trunk_height")
		if err != nil {
			return err
		}
		t.foliageHeight = max(4, t.trunkHeight-h)
	case "minecraft:mega_pine_foliage_placer":
		h, err := t.foliageProviderSample("crown_height")
		if err != nil {
			return err
		}
		t.foliageHeight = h
	case "minecraft:acacia_foliage_placer":
		t.foliageHeight = 0
	case "minecraft:dark_oak_foliage_placer":
		// DarkOakFoliagePlacer.foliageHeight is `iconst_4; ireturn`: the RandomSource
		// argument is never read, so this is a constant, not a sample. Its
		// createFoliage then ignores the value too - the rows are fixed - but
		// doPlace's own bookkeeping still uses it.
		t.foliageHeight = 4
	default:
		// What this reports is the first un-modelled part in sampling order, not the set
		// of parts that would fail: trunkHeightFromPlacer implements the generic
		// TrunkPlacer.getTreeHeight and so succeeds even for a trunk this build cannot
		// place, which is why a dark_oak tree is counted here as foliage_placer and never
		// reaches the trunk refusal in placeTrunk. Measured in the pack, the 5 configs
		// carrying dark_oak_foliage_placer are exactly the 5 carrying
		// dark_oak_trunk_placer - so a tally line names one class and the work needs two.
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	t.heightAboveFoliage = t.trunkHeight - t.foliageHeight

	base, err := t.foliagePlacerBaseRadius()
	if err != nil {
		return err
	}
	t.foliageRadius = base
	if t.config.FoliagePlacer.Type == "minecraft:pine_foliage_placer" {
		// PineFoliagePlacer.foliageRadius = super.foliageRadius(random, i) +
		// random.nextInt(max(1, i + 1)), and the i doPlace hands it is
		// trunkHeight - foliageHeight rather than the trunk height: an extra draw
		// the blob has not, on a bound that differs from the trunk height almost
		// always.
		span := t.heightAboveFoliage + 1
		if span < 1 {
			span = 1
		}
		t.foliageRadius += int(t.random.NextIntN(int32(span)))
	}
	return nil
}

// trunkHeightFromPlacer is TrunkPlacer.getTreeHeight:
// base_height + nextInt(height_rand_a + 1) + nextInt(height_rand_b + 1), where a
// zero bound still draws nextInt(1) - the draw happens because the bound is added
// before the test, so both ranges are always consumed.
func (t *treePlacer) trunkHeightFromPlacer() (int, error) {
	base, ok := t.config.TrunkPlacer.Scalar("base_height")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar base_height", t.config.TrunkPlacer.Type)
	}
	// getTreeHeight adds both nextInt(rand+1) terms unconditionally, so a zero
	// bound still consumes a draw; skipping it here would desynchronise every
	// later position in the feature.
	height := base
	boundA, ok := t.config.TrunkPlacer.Scalar("height_rand_a")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar height_rand_a", t.config.TrunkPlacer.Type)
	}
	height += int(t.random.NextIntN(int32(boundA + 1)))
	boundB, ok := t.config.TrunkPlacer.Scalar("height_rand_b")
	if !ok {
		return 0, fmt.Errorf("world: %q has no scalar height_rand_b", t.config.TrunkPlacer.Type)
	}
	height += int(t.random.NextIntN(int32(boundB + 1)))
	return height, nil
}

func (t *treePlacer) foliagePlacerBaseRadius() (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider("radius")
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("world: %q has no radius field", t.config.FoliagePlacer.Type)
	}
	return provider.Sample(t.random), nil
}

func (t *treePlacer) foliageProviderSample(name string) (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider(name)
	if err != nil {
		return 0, fmt.Errorf("world: %s: %s is unreadable: %w", t.config.FoliagePlacer.Type, name, err)
	}
	if !ok {
		return 0, fmt.Errorf("world: %s has no %s", t.config.FoliagePlacer.Type, name)
	}
	return provider.Sample(t.random), nil
}

func (t *treePlacer) stateAt(x, y, z int) uint16 { return t.r.getBlock(x, y, z) }

// validTreePos is TreeFeature.validTreePos: air, or in LEAVES, or in
// REPLACEABLE_BY_TREES. Membership is resolved per block, so a waterlogged, snowy
// or aged variant counts - the mistake that silently disabled the moss patches.
func (t *treePlacer) validTreePos(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	return int(id) < totalBlockStates && tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0
}

// isPersistentLeaf is the guard tryPlaceLeaf tests first. getValueOrElse on a block
// without the property yields false, so ordinary terrain is never "persistent" and
// only persistent leaves are protected.
func (t *treePlacer) isPersistentLeaf(x, y, z int) bool {
	initTreeStaticTables()
	id := t.stateAt(x, y, z)
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagPersistentLeaf != 0
}

// placeLeaf is FoliagePlacer.tryPlaceLeaf.
//
// The order is the whole point: the position tests run BEFORE
// foliageProvider.getState, so a rejected cell never draws. Sampling first would
// shift every later draw in the feature. A cell the placer's own skip test refused
// never even reaches tryPlaceLeaf, which is why it arrives as a tag rather than as a
// world query.
func (t *treePlacer) placeLeaf(x, y, z int, skip drawFreeCell) (bool, error) {
	if skip != cellIsPlaceable {
		return false, nil
	}
	tags := t.ensureTags()
	existing := t.stateAt(x, y, z)
	if int(existing) < totalBlockStates {
		if treeStaticFlags[existing]&treeFlagPersistentLeaf != 0 {
			return false, nil
		}
		if !isAirState(existing) && tags.tagFlags[existing]&(tfLeaf|tfReplaceableByTrees) == 0 {
			return false, nil
		}
	} else if !isAirState(existing) {
		return false, nil
	}
	prov := t.foliageProv
	if prov == nil {
		var err error
		prov, err = tags.getCompiledStateProvider(t.config.FoliageProvider.Raw)
		if err != nil {
			return false, err
		}
		t.foliageProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	if int(state) >= totalBlockStates || stateByIDTable[state].Name == "" {
		return false, fmt.Errorf("world: foliage provider returned unknown state %d", state)
	}
	if treeStaticFlags[state]&treeFlagHasWaterlogged != 0 {
		// isFluidAtPosition(FluidState::isSourceOfType(WATER)): source water only,
		// so flowing water beside a canopy does not wet it.
		wet := int(existing) < totalBlockStates && treeStaticFlags[existing]&treeFlagWaterSource != 0
		if wi := treeWaterlogIdx[state]; wi != 0 {
			if wet {
				state = treeWaterlogVariants[wi-1][1]
			} else {
				state = treeWaterlogVariants[wi-1][0]
			}
		}
	}
	t.r.setBlock(x, y, z, state)
	if t.config.FoliagePlacer.Type == "minecraft:cherry_foliage_placer" {
		if t.leafPositions == nil {
			t.leafPositions = make(map[[3]int]bool, 128)
		}
		t.leafPositions[[3]int{x, y, z}] = true
	}
	// TreeFeature$1.set records every leaf it writes, whether or not the world
	// accepted it, and BeehiveDecorator reads the first of them.
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z})
	return true, nil
}

// placeLeavesRow is FoliagePlacer.placeLeavesRow: the square from -radius to
// radius+extra, extra being 1 only for a double trunk, offset from the attachment
// position by (dx, y, dz).
func (t *treePlacer) placeLeavesRow(at trunkAttachment, radius, y int) error {
	extra := 0
	if at.doubleTrunk {
		extra = 1
	}
	for dx := -radius; dx <= radius+extra; dx++ {
		for dz := -radius; dz <= radius+extra; dz++ {
			skip := cellIsPlaceable
			if t.shouldSkipLocationSigned(dx, y, dz, radius, at.doubleTrunk) {
				skip = cellIsSkippedByPlacer
			}
			if _, err := t.placeLeaf(at.x+dx, at.y+y, at.z+dz, skip); err != nil {
				return err
			}
		}
	}
	return nil
}

// placeLeavesRowWithHangingLeavesBelow is FoliagePlacer.placeLeavesRowWithHangingLeavesBelow,
// used by CherryFoliagePlacer on its bottom two rows.
func (t *treePlacer) placeLeavesRowWithHangingLeavesBelow(at trunkAttachment, radius, y int, hangingLeavesChance, hangingLeavesExtensionChance float32) error {
	if err := t.placeLeavesRow(at, radius, y); err != nil {
		return err
	}
	extra := 0
	if at.doubleTrunk {
		extra = 1
	}
	logPos := [3]int{at.x, at.y - 1, at.z}
	for dirIdx, alongEdge := range darkOakDirections {
		toEdge := darkOakDirections[(dirIdx+1)&3]
		offsetToEdge := radius
		if toEdge[0] > 0 || toEdge[1] > 0 {
			offsetToEdge = radius + extra
		}
		px := at.x + toEdge[0]*offsetToEdge - alongEdge[0]*radius
		py := at.y + y - 1
		pz := at.z + toEdge[1]*offsetToEdge - alongEdge[1]*radius
		for offsetAlongEdge := -radius; offsetAlongEdge < radius+extra; offsetAlongEdge++ {
			if t.leafPositions[[3]int{px, py + 1, pz}] {
				placed, err := t.tryPlaceExtension(hangingLeavesChance, logPos, px, py, pz)
				if err != nil {
					return err
				}
				if placed {
					if _, err := t.tryPlaceExtension(hangingLeavesExtensionChance, logPos, px, py-1, pz); err != nil {
						return err
					}
				}
			}
			px += alongEdge[0]
			pz += alongEdge[1]
		}
	}
	return nil
}

func (t *treePlacer) tryPlaceExtension(chance float32, logPos [3]int, x, y, z int) (bool, error) {
	if abs(x-logPos[0])+abs(y-logPos[1])+abs(z-logPos[2]) >= 7 {
		return false, nil
	}
	if t.random.NextFloat() > chance {
		return false, nil
	}
	return t.placeLeaf(x, y, z, cellIsPlaceable)
}

// shouldSkipLocationSigned measures distance to the nearer of two trunk columns
// when a giant tree's canopy covers both.
func (t *treePlacer) shouldSkipLocationSigned(dx, y, dz, radius int, doubleTrunk bool) bool {
	// DarkOakFoliagePlacer overrides this method, and its rule reads the SIGNED
	// coordinates against the row's own radius - the fold below happens in super,
	// which it then still calls. It applies only to the middle row of a double
	// trunk, and only in both axes at once.
	if t.config.FoliagePlacer.Type == "minecraft:dark_oak_foliage_placer" && y == 0 && doubleTrunk &&
		(dx == -radius || dx >= radius) && (dz == -radius || dz >= radius) {
		return true
	}
	ax, az := abs(dx), abs(dz)
	if doubleTrunk {
		ax = min(ax, abs(dx-1))
		az = min(az, abs(dz-1))
	}
	return t.shouldSkipLocation(ax, y, az, radius, doubleTrunk)
}

// shouldSkipLocation is per placer type, and each implemented case is read from
// bytecode. The y argument is the row offset, which blob uses and the cone
// placers do not.
func (t *treePlacer) shouldSkipLocation(ax, y, az, radius int, doubleTrunk bool) bool {
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer":
		// Only exact corners are candidates, and only then does it draw. The corner
		// is dropped when the draw says so, but kept on every non-bottom row:
		// nextInt(2) == 0 || y == 0.
		if ax != radius || az != radius {
			return false
		}
		return t.random.NextIntN(2) == 0 || y == 0
	case "minecraft:bush_foliage_placer":
		return ax == radius && az == radius && t.random.NextIntN(2) == 0
	case "minecraft:acacia_foliage_placer":
		if y == 0 {
			return (ax > 1 || az > 1) && ax != 0 && az != 0
		}
		return ax == radius && az == radius && radius > 0
	case "minecraft:fancy_foliage_placer":
		// A round canopy: skip outside the circle of the row radius, measured from
		// the cell centre rather than the corner.
		return square(float32(ax)+0.5)+square(float32(az)+0.5) > float32(radius*radius)
	case "minecraft:pine_foliage_placer", "minecraft:spruce_foliage_placer":
		// Pure geometry, no draw at all, and identical in both classes.
		return ax == radius && az == radius && radius > 0
	case "minecraft:mega_pine_foliage_placer", "minecraft:jungle_foliage_placer":
		// Two tests: the far corner of the double-trunk square, then the circle.
		return ax+az >= 7 || ax*ax+az*az > radius*radius
	case "minecraft:cherry_foliage_placer":
		if !t.cherryHolesLoaded {
			wideBottom, _ := t.config.FoliagePlacer.Float("wide_bottom_layer_hole_chance")
			cornerHole, _ := t.config.FoliagePlacer.Float("corner_hole_chance")
			t.cherryWideBottom = float32(wideBottom)
			t.cherryCornerHole = float32(cornerHole)
			t.cherryHolesLoaded = true
		}
		if y == -1 && (ax == radius || az == radius) && t.random.NextFloat() < t.cherryWideBottom {
			return true
		}
		corner := ax == radius && az == radius
		if radius > 2 {
			return corner || (ax+az > radius*2-2 && t.random.NextFloat() < t.cherryCornerHole)
		}
		return corner && t.random.NextFloat() < t.cherryCornerHole
	case "minecraft:dark_oak_foliage_placer":
		// Two row rules and nothing else, both on folded coordinates against the
		// row's own radius. The bottom row of a SINGLE trunk loses exactly its far
		// corner; and the row one above the middle loses a diagonal band, whether or
		// not the trunk is double - which is why doubleTrunk is tested only in the
		// first arm.
		if y == -1 {
			return !doubleTrunk && ax == radius && az == radius
		}
		if y == 1 {
			return ax+az > 2*radius-2
		}
		return false
	}
	return false
}

func square(v float32) float32 { return v * v }

// unmodelledPart says a configured tree named a placer or decorator this build has not
// read from the jar. It is a distinct error rather than a fmt.Errorf because the
// region decorator walks a 5x5 block of sources, so a tree chain belonging to a
// neighbouring biome must not abort the chunk being generated: the arm turns this into
// a counted gap and carries on, while every other error still propagates.
type unmodelledPart struct {
	kind string
	name string
}

func (u *unmodelledPart) Error() string {
	return fmt.Sprintf("world: %s %q is not modelled", u.kind, u.name)
}

func (u *unmodelledPart) Is(target error) bool { return target == errUnmodelled }

// errUnmodelled is the sentinel unmodelledPart matches.
var errUnmodelled = errors.New("unmodelled")

// placeBelowTrunk is TrunkPlacer.placeBelowTrunkBlock, which asks
// below_trunk_provider's getOptionalState: when no rule matched and the provider
// declares no fallback it writes nothing at all, rather than writing back the
// block that is already there.
func (t *treePlacer) placeBelowTrunk(x, y, z int) error {
	if len(t.config.BelowTrunkProvider) == 0 {
		return nil
	}
	prov := t.belowTrunkProv
	if prov == nil {
		var err error
		prov, err = t.ensureTags().getCompiledStateProvider(t.config.BelowTrunkProvider)
		if err != nil {
			return err
		}
		t.belowTrunkProv = prov
	}
	position := worldgen.FeaturePosition{X: x, Y: y, Z: z}
	state, ok, err := t.r.sampleOptionalCompiledStateProvider(t.set, prov, t.random, position)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	t.r.setBlock(x, y, z, state)
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return nil
}

// placeLogAt is TrunkPlacer.placeLog: validTreePos is tested before the trunk
// provider is sampled, so a cell the trunk cannot grow through costs no draw.
func (t *treePlacer) placeLogAt(x, y, z int) error {
	_, err := t.placeLogBoolWithAxis(x, y, z, "")
	return err
}

func (t *treePlacer) placeLogBoolAt(x, y, z int) (bool, error) {
	return t.placeLogBoolWithAxis(x, y, z, "")
}

// placeLogWithAxis is placeLog with the Function<BlockState,BlockState> argument,
// which FancyTrunkPlacer uses to re-orient each log along its limb. A block without
// an axis property is left alone, because the bytecode calls trySetValue.
func (t *treePlacer) placeLogWithAxis(x, y, z int, axis string) error {
	_, err := t.placeLogBoolWithAxis(x, y, z, axis)
	return err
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

func (t *treePlacer) placeLogBoolWithAxis(x, y, z int, axis string) (bool, error) {
	if !t.validTreePos(x, y, z) {
		return false, nil
	}
	prov := t.trunkProv
	if prov == nil {
		var err error
		prov, err = t.ensureTags().getCompiledStateProvider(t.config.TrunkProvider.Raw)
		if err != nil {
			return false, err
		}
		t.trunkProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	if axis != "" {
		if int(state) >= totalBlockStates || stateByIDTable[state].Name == "" {
			return false, fmt.Errorf("world: trunk provider returned unknown state %d", state)
		}
		state = stateWithAxisFast(state, axis)
	}
	t.r.setBlock(x, y, z, state)
	// The trunk placer's setter is the BiConsumer that fills Context's logs list, so
	// every log - and the block under it - is part of what a decorator sees.
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return true, nil
}

// supportsAllParts answers, before a single block is written, whether every placer and
// decorator this config names has been modelled.
//
// Without it an un-modelled canopy left a finished trunk behind: placeTrunk paints the
// logs and only then does the foliage switch fail, so a dark oak in a border forest put
// 57 log cells into the land chunks and no leaves anywhere, which is worse than not
// placing the tree - it is a trunk with nothing on it, plus a stream that has already
// spent its draws. The check is pure, so the tree either places as a whole or not at all.
func (t *treePlacer) supportsAllParts() error {
	// Type lookups only. Asking the placer for its height would sample the two
	// nextInt calls getTreeHeight makes, and a check that runs before the decision has
	// to leave the stream exactly where it found it - the same rule that makes a
	// rejected cell free everywhere else in this file.
	switch t.config.TrunkPlacer.Type {
	case "minecraft:straight_trunk_placer", "minecraft:giant_trunk_placer",
		"minecraft:fancy_trunk_placer", "minecraft:dark_oak_trunk_placer",
		"minecraft:forking_trunk_placer", "minecraft:mega_jungle_trunk_placer",
		"minecraft:cherry_trunk_placer", "minecraft:bending_trunk_placer",
		"minecraft:upwards_branching_trunk_placer":
	default:
		return &unmodelledPart{kind: "trunk_placer", name: t.config.TrunkPlacer.Type}
	}
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer", "minecraft:fancy_foliage_placer", "minecraft:pine_foliage_placer",
		"minecraft:spruce_foliage_placer", "minecraft:mega_pine_foliage_placer",
		"minecraft:dark_oak_foliage_placer", "minecraft:acacia_foliage_placer",
		"minecraft:bush_foliage_placer", "minecraft:jungle_foliage_placer",
		"minecraft:cherry_foliage_placer", "minecraft:random_spread_foliage_placer":
	default:
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	if len(t.config.RootPlacer) > 0 {
		m, err := t.ensureTags().getMangroveRootPlacer(t.config.RootPlacer)
		if err != nil {
			return err
		}
		if m.typ != "minecraft:mangrove_root_placer" {
			return &unmodelledPart{kind: "root_placer", name: m.typ}
		}
	}
	return nil
}

// isFree is TrunkPlacer.isFree: a trunk may also grow through an existing log,
// which validTreePos alone would refuse. Giant trunks test this, straight ones test
// validTreePos, and the difference is visible on the second column of a mega tree
// that overlaps a previous tree's leaves-turned-logs.
func (t *treePlacer) isFree(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	if int(id) < totalBlockStates && tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees|tfLog) != 0 {
		return true
	}
	if t.config.TrunkPlacer.Type == "minecraft:upwards_branching_trunk_placer" {
		if !t.growThroughLoaded {
			t.growThroughLoaded = true
			if raw, ok := t.config.TrunkPlacer.Fields["can_grow_through"]; ok {
				if tbl, err := tags.getBlockListOrTagTable(raw); err == nil {
					t.growThroughTbl = tbl
				}
			}
		}
		if t.growThroughTbl != nil && int(id) < totalBlockStates && t.growThroughTbl[id] {
			return true
		}
	}
	return false
}

// placeLogIfFreeAt is TrunkPlacer.placeLogIfFree, the gate GiantTrunkPlacer uses.
func (t *treePlacer) placeLogIfFreeAt(x, y, z int) error {
	if !t.isFree(x, y, z) {
		return nil
	}
	return t.placeLogAt(x, y, z)
}

// trunkAttachment is one FoliagePlacer.FoliageAttachment.
type trunkAttachment struct {
	x, y, z     int
	radiusExtra int
	doubleTrunk bool
}

// placeTrunk runs the trunk placer, then paints each canopy it reports.
func (t *treePlacer) placeTrunk(x, y, z int) error {
	var attachments []trunkAttachment
	switch t.config.TrunkPlacer.Type {
	case "minecraft:straight_trunk_placer":
		if err := t.placeBelowTrunk(x, y-1, z); err != nil {
			return err
		}
		for i := 0; i < t.trunkHeight; i++ {
			if err := t.placeLogAt(x, y+i, z); err != nil {
				return err
			}
		}
		// StraightTrunkPlacer returns one attachment at pos.above(height) with
		// radius offset 0 and doubleTrunk false, and consumes no draws.
		attachments = append(t.attachments[:0], trunkAttachment{x: x, y: y + t.trunkHeight, z: z})
		t.attachments = attachments
	case "minecraft:giant_trunk_placer":
		var err error
		attachments, err = t.placeGiantTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:fancy_trunk_placer":
		var err error
		attachments, err = t.placeFancyTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:dark_oak_trunk_placer":
		var err error
		attachments, err = t.placeDarkOakTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:forking_trunk_placer":
		var err error
		attachments, err = t.placeForkingTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:mega_jungle_trunk_placer":
		var err error
		attachments, err = t.placeMegaJungleTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:cherry_trunk_placer":
		var err error
		attachments, err = t.placeCherryTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:bending_trunk_placer":
		var err error
		attachments, err = t.placeBendingTrunk(x, y, z)
		if err != nil {
			return err
		}
	case "minecraft:upwards_branching_trunk_placer":
		var err error
		attachments, err = t.placeUpwardsBranchingTrunk(x, y, z)
		if err != nil {
			return err
		}
	default:
		return &unmodelledPart{kind: "trunk_placer", name: t.config.TrunkPlacer.Type}
	}

	for _, at := range attachments {
		// FoliagePlacer's public createFoliage samples the offset provider once per
		// attachment and passes it down as the row the canopy starts at.
		offset, err := t.foliagePlacerOffset()
		if err != nil {
			return err
		}
		if err := t.placeFoliage(at, offset); err != nil {
			return err
		}
	}
	return nil
}

// darkOakDirections is Direction.Plane.HORIZONTAL in iteration order - NORTH, EAST,
// SOUTH, WEST - the order Util.getRandom indexes with nextInt(4). Each entry is the
// (stepX, stepZ) the trunk drifts by.
var darkOakDirections = [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}

var tree2x2Corners = [4][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}}

var giantTrunkExtraCorners = [3][2]int{{1, 0}, {1, 1}, {0, 1}}

// placeDarkOakTrunk is DarkOakTrunkPlacer.placeTrunk: a 2x2 column that leans by at
// most two cells near the top, a canopy on the drifted crown, and one branch per cell
// of a ring that actually rolled the die.
//
// Three details are what make this match rather than merely look like a fat oak:
//   - the four below-trunk writes happen at the UNDRIFTED corners and before any
//     draw, so the dirt patch under a leaning tree stays where the tree started;
//   - a cell that fails the die spends one nextInt(3) and no length draw, and the
//     ring is walked dx-major over -1..2 in both axes, skipping only the 2x2
//     footprint - so the attachment order, and therefore the canopy order, is fixed;
//   - the branches hang from the ORIGINAL x/z, not the drifted column, while the
//     crown attachment sits at the drifted one and at topY = y + height - 1, i.e. on
//     the topmost trunk cell rather than above it.
func (t *treePlacer) placeDarkOakTrunk(x, y, z int) ([]trunkAttachment, error) {
	for _, c := range tree2x2Corners {
		if err := t.placeBelowTrunk(x+c[0], y-1, z+c[1]); err != nil {
			return nil, err
		}
	}
	direction := darkOakDirections[int(t.random.NextIntN(4))]
	// The lean starts at this row and costs the budget one cell at a time.
	threshold := t.trunkHeight - int(t.random.NextIntN(4))
	budget := 2 - int(t.random.NextIntN(3))
	topY := y + t.trunkHeight - 1

	curX, curZ := x, z
	for row := 0; row < t.trunkHeight; row++ {
		if row >= threshold && budget > 0 {
			curX += direction[0]
			curZ += direction[1]
			budget--
		}
		if !t.isAirOrLeaves(curX, y+row, curZ) {
			// The whole 2x2 row is skipped, but the drift already happened, so a
			// blocked row still moves the column - the lean survives its gaps.
			continue
		}
		for _, c := range tree2x2Corners {
			if err := t.placeLogAt(curX+c[0], y+row, curZ+c[1]); err != nil {
				return nil, err
			}
		}
	}

	attachments := append(t.attachments[:0], trunkAttachment{x: curX, y: topY, z: curZ, doubleTrunk: true})
	for dx := -1; dx <= 2; dx++ {
		for dz := -1; dz <= 2; dz++ {
			if dx >= 0 && dx <= 1 && dz >= 0 && dz <= 1 {
				continue
			}
			if t.random.NextIntN(3) > 0 {
				continue
			}
			length := 2 + int(t.random.NextIntN(3))
			for k := 0; k < length; k++ {
				if err := t.placeLogAt(x+dx, topY-k-1, z+dz); err != nil {
					return nil, err
				}
			}
			attachments = append(attachments, trunkAttachment{x: x + dx, y: topY, z: z + dz})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

// isAirOrLeaves is TreeFeature.isAirOrLeaves - air or the LEAVES tag, and unlike
// validTreePos NOT the replaceable_by_trees tag. DarkOakTrunkPlacer guards a whole
// trunk row with it, testing only the drifted corner and then skipping all four cells.
func (t *treePlacer) isAirOrLeaves(x, y, z int) bool {
	id := t.stateAt(x, y, z)
	if isAirState(id) {
		return true
	}
	tags := t.ensureTags()
	return int(id) < totalBlockStates && tags.tagFlags[id]&tfLeaf != 0
}

// fancyFoliageCoord is FancyTrunkPlacer.FoliageCoords: an attachment plus the y of
// the trunk cell that branch started from. The pair travels together because
// makeBranches draws the branch again after the canopy list has been filtered.
type fancyFoliageCoord struct {
	at         trunkAttachment
	branchBase int
}

// placeFancyTrunk is FancyTrunkPlacer.placeTrunk - the curved oak that a third of
// plains trees are, and the reason this file cannot stay blob-only.
//
// It works in doubles and in that order: two nextFloat draws per candidate branch,
// one per (m) iteration, and the draws are consumed before makeLimb decides whether
// the limb fits. treeShape's 0.3 cut then skips the lowest rows without drawing.
func (t *treePlacer) placeFancyTrunk(x, y, z int) ([]trunkAttachment, error) {
	const (
		trunkHeightScale  = 0.618
		clusterDensity    = 13.0
		branchSlope       = 0.381
		branchLengthMagic = 0.328
	)
	cluster := t.trunkHeight + 2
	top := floorFloat64(float64(cluster) * trunkHeightScale)
	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	limbs := min(1, floorFloat64(1.382+math.Pow(float64(cluster)/clusterDensity, 2.0)))
	limit := y + top

	coords := append(t.fancyCoords[:0], fancyFoliageCoord{at: trunkAttachment{x: x, y: y + cluster - 5, z: z}, branchBase: limit})
	for row := cluster - 5; row >= 0; row-- {
		shape := fancyTreeShape(cluster, row)
		if shape < 0 {
			continue
		}
		for limb := 0; limb < limbs; limb++ {
			radius := float64(shape) * (float64(t.random.NextFloat()) + branchLengthMagic)
			angle := float64(t.random.NextFloat()*2.0) * math.Pi
			bx := x + floorFloat64(radius*math.Sin(angle)+0.5)
			by := y + row - 1
			bz := z + floorFloat64(radius*math.Cos(angle)+0.5)
			ok, err := t.makeLimb(bx, by, bz, bx, by+5, bz, false)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			dx, dz := x-bx, z-bz
			reach := float64(by) - math.Sqrt(float64(dx*dx+dz*dz))*branchSlope
			base := int(reach)
			if reach > float64(limit) {
				base = limit
			}
			ok, err = t.makeLimb(x, base, z, bx, by, bz, false)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			coords = append(coords, fancyFoliageCoord{at: trunkAttachment{x: bx, y: by, z: bz}, branchBase: base})
		}
	}

	// The trunk itself, drawn last of the unbranching limbs and with its result
	// discarded: makeLimb's return value only matters to the branch tests.
	if _, err := t.makeLimb(x, y, z, x, y+top, z, true); err != nil {
		return nil, err
	}
	for _, c := range coords {
		if c.at.x == x && c.at.y == c.branchBase && c.at.z == z {
			continue
		}
		if !t.trimFancyBranches(cluster, c.branchBase-y) {
			continue
		}
		if _, err := t.makeLimb(x, c.branchBase, z, c.at.x, c.at.y, c.at.z, true); err != nil {
			return nil, err
		}
	}
	t.fancyCoords = coords
	out := t.attachments[:0]
	for _, c := range coords {
		if t.trimFancyBranches(cluster, c.branchBase-y) {
			out = append(out, c.at)
		}
	}
	t.attachments = out
	return out, nil
}

// makeLimb is FancyTrunkPlacer.makeLimb: a line rasterised in unit steps. With
// adjustRadius it paints each step through placeLog and so can never fail; without
// it, it is a pure probe that stops at the first cell the tree cannot occupy.
func (t *treePlacer) makeLimb(fromX, fromY, fromZ, toX, toY, toZ int, adjustRadius bool) (bool, error) {
	if !adjustRadius && fromX == toX && fromY == toY && fromZ == toZ {
		return true, nil
	}
	dx, dy, dz := toX-fromX, toY-fromY, toZ-fromZ
	steps := max(abs(dx), max(abs(dy), abs(dz)))
	// steps can be 0 only when the endpoints coincide, which the guard above has
	// already handled for the probe case. For a painting limb it has not: Java
	// divides by zero there, and Mth.floor turns NaN into 0, so the single step
	// lands on the origin.
	var fx, fy, fz float32
	if steps > 0 {
		fx, fy, fz = float32(dx)/float32(steps), float32(dy)/float32(steps), float32(dz)/float32(steps)
	}
	for i := 0; i <= steps; i++ {
		px := fromX + floorFloat32(0.5+float32(i)*fx)
		py := fromY + floorFloat32(0.5+float32(i)*fy)
		pz := fromZ + floorFloat32(0.5+float32(i)*fz)
		if !adjustRadius {
			if !t.isFree(px, py, pz) {
				return false, nil
			}
			continue
		}
		if err := t.placeLogWithAxis(px, py, pz, fancyLogAxis(fromX, fromZ, px, pz)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// fancyLogAxis is getLogAxis: whichever horizontal axis moved further, or Y when the
// limb is vertical.
func fancyLogAxis(fromX, fromZ, toX, toZ int) string {
	dx, dz := abs(toX-fromX), abs(toZ-fromZ)
	if max(dx, dz) == 0 {
		return "y"
	}
	if dx == max(dx, dz) {
		return "x"
	}
	return "z"
}

// trimFancyBranches is trimBranches: a branch whose base sits below 20% of the
// cluster height is dropped, both from the redraw and from the canopy list.
func (t *treePlacer) trimFancyBranches(cluster, offset int) bool {
	return float64(offset) >= float64(cluster)*0.2
}

// fancyTreeShape is treeShape: the trunk is a circle segment, and rows below the
// 0.3 cut are refused with -1 rather than 0, which is what distinguishes "do not
// even draw" from "draw nothing".
func fancyTreeShape(cluster, row int) float32 {
	if float32(row) < float32(cluster)*0.3 {
		return -1
	}
	f := float32(cluster) / 2.0
	g := f - float32(row)
	h := float32(math.Sqrt(float64(f*f - g*g)))
	switch {
	case g == 0:
		h = f
	case absF32(g) >= f:
		return 0
	}
	return h * 0.5
}

func absF32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// floorFloat64 is Mth.floor(double), same truncating-and-saturating cast as the
// float case.
func floorFloat64(v float64) int {
	switch {
	case math.IsNaN(v):
		return 0
	case math.IsInf(v, 1), v >= math.MaxInt32:
		return math.MaxInt32
	case math.IsInf(v, -1), v <= math.MinInt32:
		return math.MinInt32
	}
	i := int(v)
	if v < 0 {
		i--
	}
	return i
}

func (t *treePlacer) foliagePlacerOffset() (int, error) {
	provider, ok, err := t.config.FoliagePlacer.Provider("offset")
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("world: %q has no offset field", t.config.FoliagePlacer.Type)
	}
	return provider.Sample(t.random), nil
}

// placeFoliage paints one canopy. Each loop is transcribed from its placer's
// createFoliage body, whose arguments arrive as (maxFreeHeight, attachment,
// foliageHeight, foliageRadius, offset) - so the row count comes from
// foliageHeight and the width from foliageRadius.
//
// MegaPineFoliagePlacer is the exception: it iterates absolute y values and calls
// placeLeavesRow with y = 0, which is why it builds a fresh attachment per row
// rather than passing an offset.
func (t *treePlacer) placeFoliage(at trunkAttachment, offset int) error {
	switch t.config.FoliagePlacer.Type {
	case "minecraft:blob_foliage_placer":
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			// Math.max(0, radius + radiusOffset - 1 - rowY/2), with rowY/2
			// truncating toward zero exactly as Java's integer division does.
			radius := max(0, t.foliageRadius+at.radiusExtra-1-rowY/2)
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:fancy_foliage_placer":
		// A sphere: the full radius on every row but the first and last.
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			radius := t.foliageRadius
			if rowY != offset && rowY != offset-t.foliageHeight {
				radius++
			}
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:spruce_foliage_placer":
		// The width breathes: it grows until it reaches a limit that itself grows,
		// then collapses to a recorded value. Which row it collapses on is not the
		// bottom row, so this cannot be written as a cone.
		current, limit, nextLimit := int(t.random.NextIntN(2)), 1, 0
		for rowY := offset; rowY >= -t.foliageHeight; rowY-- {
			if err := t.placeLeavesRow(at, current, rowY); err != nil {
				return err
			}
			if current < limit {
				current++
				continue
			}
			current = nextLimit
			nextLimit = 1
			limit = min(limit+1, t.foliageRadius+at.radiusExtra)
		}
	case "minecraft:mega_pine_foliage_placer":
		if t.foliageHeight == 0 {
			// The crown slope divides by it. No config in the pack can reach this -
			// crown_height is at least 3 - so it is an error rather than a
			// reproduction of Java's saturating division.
			return fmt.Errorf("world: %s at (%d,%d,%d) has foliageHeight 0, which divides the crown slope by zero", t.config.FoliagePlacer.Type, at.x, at.y, at.z)
		}
		lastRadius := 0
		for rowY := at.y - t.foliageHeight + offset; rowY <= at.y+offset; rowY++ {
			distance := at.y - rowY
			radius := t.foliageRadius + at.radiusExtra + floorFloat32(float32(distance)/float32(t.foliageHeight)*3.5)
			if distance > 0 && radius == lastRadius && rowY&1 == 0 {
				radius++
			}
			row := trunkAttachment{x: at.x, y: rowY, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
			if err := t.placeLeavesRow(row, radius, 0); err != nil {
				return err
			}
			lastRadius = radius
		}
	case "minecraft:pine_foliage_placer":
		layerRadius := 0
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			if err := t.placeLeavesRow(at, layerRadius, rowY); err != nil {
				return err
			}
			if layerRadius >= 1 && rowY == offset-t.foliageHeight+1 {
				// One row before the bottom the cone closes again.
				layerRadius--
			} else if layerRadius < t.foliageRadius+at.radiusExtra {
				layerRadius++
			}
		}
	case "minecraft:dark_oak_foliage_placer":
		// DarkOakFoliagePlacer.createFoliage reads neither foliageHeight nor the
		// maxFreeHeight argument nor the attachment's radiusOffset: the rows are a
		// fixed shape around the attachment and only the offset provider shifts
		// them. A double trunk paints three rows and then spends ONE nextBoolean
		// that gates a fourth - drawn even when it declines it - and a single trunk
		// paints two, with no draw at all. The order is the stream's order.
		//
		// The offset goes into the attachment's own y, exactly as vanilla folds it
		// into `attachment.pos().above(offset)` before the row loop, because this
		// placer's skip rules read the row offset itself (-1, 0, +1, +2). Folding it
		// into the row argument instead - which is what the other cases here do,
		// harmlessly for them because their rules ignore y - would silently move
		// those rules if a pack ever gave dark oak a non-zero offset. All five of
		// 26.1.2's configs use 0, so this choice is measured as output-neutral here
		// and load-bearing only for a pack that is not this one.
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		if at.doubleTrunk {
			if err := t.placeLeavesRow(base, t.foliageRadius+2, -1); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+3, 0); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+2, 1); err != nil {
				return err
			}
			if t.random.NextBoolean() {
				// The cap row keeps the base radius: no +2, no +3.
				if err := t.placeLeavesRow(base, t.foliageRadius, 2); err != nil {
					return err
				}
			}
		} else {
			if err := t.placeLeavesRow(base, t.foliageRadius+2, -1); err != nil {
				return err
			}
			if err := t.placeLeavesRow(base, t.foliageRadius+1, 0); err != nil {
				return err
			}
		}
	case "minecraft:acacia_foliage_placer":
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		if err := t.placeLeavesRow(base, t.foliageRadius+at.radiusExtra, -1-t.foliageHeight); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, t.foliageRadius-1, -t.foliageHeight); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, t.foliageRadius+at.radiusExtra-1, 0); err != nil {
			return err
		}
	case "minecraft:bush_foliage_placer":
		for rowY := offset; rowY >= offset-t.foliageHeight; rowY-- {
			radius := t.foliageRadius + at.radiusExtra - 1 - rowY
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:jungle_foliage_placer":
		var leafHeight int
		if at.doubleTrunk {
			leafHeight = t.foliageHeight
		} else {
			leafHeight = 1 + int(t.random.NextIntN(2))
		}
		for rowY := offset; rowY >= offset-leafHeight; rowY-- {
			radius := t.foliageRadius + at.radiusExtra + 1 - rowY
			if err := t.placeLeavesRow(at, radius, rowY); err != nil {
				return err
			}
		}
	case "minecraft:cherry_foliage_placer":
		if _, ok := t.config.FoliagePlacer.Float("corner_hole_chance"); !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no corner_hole_chance")
		}
		if _, ok := t.config.FoliagePlacer.Float("wide_bottom_layer_hole_chance"); !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no wide_bottom_layer_hole_chance")
		}
		hangingChance, ok := t.config.FoliagePlacer.Float("hanging_leaves_chance")
		if !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no hanging_leaves_chance")
		}
		hangingExtChance, ok := t.config.FoliagePlacer.Float("hanging_leaves_extension_chance")
		if !ok {
			return fmt.Errorf("world: cherry_foliage_placer has no hanging_leaves_extension_chance")
		}
		base := trunkAttachment{x: at.x, y: at.y + offset, z: at.z, radiusExtra: at.radiusExtra, doubleTrunk: at.doubleTrunk}
		currentRadius := t.foliageRadius + at.radiusExtra - 1
		if err := t.placeLeavesRow(base, currentRadius-2, t.foliageHeight-3); err != nil {
			return err
		}
		if err := t.placeLeavesRow(base, currentRadius-1, t.foliageHeight-4); err != nil {
			return err
		}
		for rowY := t.foliageHeight - 5; rowY >= 0; rowY-- {
			if err := t.placeLeavesRow(base, currentRadius, rowY); err != nil {
				return err
			}
		}
		if err := t.placeLeavesRowWithHangingLeavesBelow(base, currentRadius, -1, float32(hangingChance), float32(hangingExtChance)); err != nil {
			return err
		}
		if err := t.placeLeavesRowWithHangingLeavesBelow(base, currentRadius-1, -2, float32(hangingChance), float32(hangingExtChance)); err != nil {
			return err
		}
	case "minecraft:random_spread_foliage_placer":
		attempts, ok := t.config.FoliagePlacer.Scalar("leaf_placement_attempts")
		if !ok {
			return fmt.Errorf("world: random_spread_foliage_placer has no leaf_placement_attempts")
		}
		for i := 0; i < attempts; i++ {
			dx := int(t.random.NextIntN(int32(t.foliageRadius))) - int(t.random.NextIntN(int32(t.foliageRadius)))
			dy := int(t.random.NextIntN(int32(t.foliageHeight))) - int(t.random.NextIntN(int32(t.foliageHeight)))
			dz := int(t.random.NextIntN(int32(t.foliageRadius))) - int(t.random.NextIntN(int32(t.foliageRadius)))
			if _, err := t.placeLeaf(at.x+dx, at.y+dy, at.z+dz, cellIsPlaceable); err != nil {
				return err
			}
		}
	default:
		return &unmodelledPart{kind: "foliage_placer", name: t.config.FoliagePlacer.Type}
	}
	return nil
}

// placeForkingTrunk is ForkingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeForkingTrunk(x, y, z int) ([]trunkAttachment, error) {
	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	leanDirIdx := int(t.random.NextIntN(4))
	leanDir := darkOakDirections[leanDirIdx]
	leanHeight := t.trunkHeight - int(t.random.NextIntN(4)) - 1
	leanSteps := 3 - int(t.random.NextIntN(3))

	attachments := t.attachments[:0]
	tx, tz := x, z
	eySet := false
	ey := 0
	for yo := 0; yo < t.trunkHeight; yo++ {
		yy := y + yo
		if yo >= leanHeight && leanSteps > 0 {
			tx += leanDir[0]
			tz += leanDir[1]
			leanSteps--
		}
		placed, err := t.placeLogBoolAt(tx, yy, tz)
		if err != nil {
			return nil, err
		}
		if placed {
			ey = yy + 1
			eySet = true
		}
	}
	if eySet {
		attachments = append(attachments, trunkAttachment{x: tx, y: ey, z: tz, radiusExtra: 1})
	}

	tx, tz = x, z
	branchDirIdx := int(t.random.NextIntN(4))
	if branchDirIdx != leanDirIdx {
		branchDir := darkOakDirections[branchDirIdx]
		branchPos := leanHeight - int(t.random.NextIntN(2)) - 1
		branchSteps := 1 + int(t.random.NextIntN(3))
		eySet = false
		for yo := branchPos; yo < t.trunkHeight && branchSteps > 0; yo, branchSteps = yo+1, branchSteps-1 {
			if yo >= 1 {
				yy := y + yo
				tx += branchDir[0]
				tz += branchDir[1]
				placed, err := t.placeLogBoolAt(tx, yy, tz)
				if err != nil {
					return nil, err
				}
				if placed {
					ey = yy + 1
					eySet = true
				}
			}
		}
		if eySet {
			attachments = append(attachments, trunkAttachment{x: tx, y: ey, z: tz})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

// placeGiantTrunk is GiantTrunkPlacer.placeTrunk: below-trunk blocks in
// (0,0), (1,0), (0,1), (1,1) order, then for each row i < trunkHeight, (0,i,0)
// always and (1,i,0), (1,i,1), (0,i,1) only when i < trunkHeight - 1.
func (t *treePlacer) placeGiantTrunk(x, y, z int) ([]trunkAttachment, error) {
	for _, c := range tree2x2Corners {
		if err := t.placeBelowTrunk(x+c[0], y-1, z+c[1]); err != nil {
			return nil, err
		}
	}
	for i := 0; i < t.trunkHeight; i++ {
		if err := t.placeLogIfFreeAt(x, y+i, z); err != nil {
			return nil, err
		}
		if i < t.trunkHeight-1 {
			for _, c := range giantTrunkExtraCorners {
				if err := t.placeLogIfFreeAt(x+c[0], y+i, z+c[1]); err != nil {
					return nil, err
				}
			}
		}
	}
	// new FoliageAttachment(pos.above(height), 0, true): the offset is 0, not 1.
	// A double trunk widens its rows through placeLeavesRow's extra column, and
	// nothing else, so adding a radius here would square the canopy twice.
	attachments := append(t.attachments[:0], trunkAttachment{x: x, y: y + t.trunkHeight, z: z, doubleTrunk: true})
	t.attachments = attachments
	return attachments, nil
}

// placeMegaJungleTrunk is MegaJungleTrunkPlacer.placeTrunk.
func (t *treePlacer) placeMegaJungleTrunk(x, y, z int) ([]trunkAttachment, error) {
	attachments, err := t.placeGiantTrunk(x, y, z)
	if err != nil {
		return nil, err
	}
	for branchHeight := t.trunkHeight - 2 - int(t.random.NextIntN(4)); branchHeight > t.trunkHeight/2; branchHeight -= 2 + int(t.random.NextIntN(4)) {
		angle := t.random.NextFloat() * (float32(math.Pi) * 2.0)
		bx, bz := 0, 0
		for b := 0; b < 5; b++ {
			bx = int(1.5 + worldgen.MthCos(float64(angle))*float32(b))
			bz = int(1.5 + worldgen.MthSin(float64(angle))*float32(b))
			if err := t.placeLogAt(x+bx, y+branchHeight-3+b/2, z+bz); err != nil {
				return nil, err
			}
		}
		attachments = append(attachments, trunkAttachment{x: x + bx, y: y + branchHeight, z: z + bz, radiusExtra: -2})
	}
	t.attachments = attachments
	return attachments, nil
}

// placeCherryTrunk is CherryTrunkPlacer.placeTrunk.
func (t *treePlacer) placeCherryTrunk(x, y, z int) ([]trunkAttachment, error) {
	branchCountProv, ok, err := t.config.TrunkPlacer.Provider("branch_count")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_count")
	}
	branchHorizProv, ok, err := t.config.TrunkPlacer.Provider("branch_horizontal_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_horizontal_length")
	}
	branchStartProv, ok, err := t.config.TrunkPlacer.Provider("branch_start_offset_from_top")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_start_offset_from_top")
	}
	branchEndProv, ok, err := t.config.TrunkPlacer.Provider("branch_end_offset_from_top")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: cherry_trunk_placer missing branch_end_offset_from_top")
	}

	if err := t.placeBelowTrunk(x, y-1, z); err != nil {
		return nil, err
	}
	firstBranchOffset := max(0, t.trunkHeight-1+branchStartProv.Sample(t.random))
	secondBranchStartProv := worldgen.NestedIntProvider{
		Type: "uniform",
		Min:  branchStartProv.Min,
		Max:  branchStartProv.Max - 1,
	}
	secondBranchOffset := max(0, t.trunkHeight-1+secondBranchStartProv.Sample(t.random))
	if secondBranchOffset >= firstBranchOffset {
		secondBranchOffset++
	}
	branchCount := branchCountProv.Sample(t.random)
	hasMiddle := branchCount == 3
	hasBoth := branchCount >= 2

	var actualTrunkHeight int
	if hasMiddle {
		actualTrunkHeight = t.trunkHeight
	} else if hasBoth {
		actualTrunkHeight = max(firstBranchOffset, secondBranchOffset) + 1
	} else {
		actualTrunkHeight = firstBranchOffset + 1
	}
	for i := 0; i < actualTrunkHeight; i++ {
		if err := t.placeLogAt(x, y+i, z); err != nil {
			return nil, err
		}
	}
	attachments := t.attachments[:0]
	if hasMiddle {
		attachments = append(attachments, trunkAttachment{x: x, y: y + actualTrunkHeight, z: z})
	}
	treeDirIdx := int(t.random.NextIntN(4))
	treeDir := darkOakDirections[treeDirIdx]
	sidewaysAxis := "z"
	if treeDir[0] != 0 {
		sidewaysAxis = "x"
	}
	firstAt, err := t.generateCherryBranch(x, y, z, sidewaysAxis, treeDir, firstBranchOffset, firstBranchOffset < actualTrunkHeight-1, branchHorizProv, branchEndProv)
	if err != nil {
		return nil, err
	}
	attachments = append(attachments, firstAt)
	if hasBoth {
		oppDir := [2]int{-treeDir[0], -treeDir[1]}
		secondAt, err := t.generateCherryBranch(x, y, z, sidewaysAxis, oppDir, secondBranchOffset, secondBranchOffset < actualTrunkHeight-1, branchHorizProv, branchEndProv)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, secondAt)
	}
	t.attachments = attachments
	return attachments, nil
}

func (t *treePlacer) generateCherryBranch(
	originX, originY, originZ int,
	sidewaysAxis string,
	branchDir [2]int,
	offsetFromOrigin int,
	middleContinuesUpwards bool,
	branchHorizProv, branchEndProv worldgen.NestedIntProvider,
) (trunkAttachment, error) {
	logX, logY, logZ := originX, originY+offsetFromOrigin, originZ
	branchEndPosOffsetFromOrigin := t.trunkHeight - 1 + branchEndProv.Sample(t.random)
	extendBranchAwayFromTrunk := middleContinuesUpwards || branchEndPosOffsetFromOrigin < offsetFromOrigin
	distanceToTrunk := branchHorizProv.Sample(t.random)
	if extendBranchAwayFromTrunk {
		distanceToTrunk++
	}
	endX := originX + branchDir[0]*distanceToTrunk
	endY := originY + branchEndPosOffsetFromOrigin
	endZ := originZ + branchDir[1]*distanceToTrunk

	stepsHorizontally := 1
	if extendBranchAwayFromTrunk {
		stepsHorizontally = 2
	}
	for i := 0; i < stepsHorizontally; i++ {
		logX += branchDir[0]
		logZ += branchDir[1]
		if err := t.placeLogWithAxis(logX, logY, logZ, sidewaysAxis); err != nil {
			return trunkAttachment{}, err
		}
	}
	vertStep := -1
	if endY > logY {
		vertStep = 1
	}
	for {
		distance := abs(endX-logX) + abs(endY-logY) + abs(endZ-logZ)
		if distance == 0 {
			break
		}
		chanceToGrowVertically := float32(abs(endY-logY)) / float32(distance)
		growVertically := t.random.NextFloat() < chanceToGrowVertically
		if growVertically {
			logY += vertStep
			if err := t.placeLogAt(logX, logY, logZ); err != nil {
				return trunkAttachment{}, err
			}
		} else {
			logX += branchDir[0]
			logZ += branchDir[1]
			if err := t.placeLogWithAxis(logX, logY, logZ, sidewaysAxis); err != nil {
				return trunkAttachment{}, err
			}
		}
	}
	return trunkAttachment{x: endX, y: endY + 1, z: endZ}, nil
}

// placeBendingTrunk is BendingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeBendingTrunk(x, y, z int) ([]trunkAttachment, error) {
	minHeightForLeaves, ok := t.config.TrunkPlacer.Scalar("min_height_for_leaves")
	if !ok {
		return nil, fmt.Errorf("world: bending_trunk_placer missing min_height_for_leaves")
	}
	bendLengthProv, ok, err := t.config.TrunkPlacer.Provider("bend_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: bending_trunk_placer missing bend_length")
	}
	dir := darkOakDirections[int(t.random.NextIntN(4))]
	logHeight := t.trunkHeight - 1
	px, py, pz := x, y, z
	if err := t.placeBelowTrunk(px, py-1, pz); err != nil {
		return nil, err
	}
	attachments := t.attachments[:0]
	for i := 0; i <= logHeight; i++ {
		if i+1 >= logHeight+int(t.random.NextIntN(2)) {
			px += dir[0]
			pz += dir[1]
		}
		if t.validTreePos(px, py, pz) {
			if err := t.placeLogAt(px, py, pz); err != nil {
				return nil, err
			}
		}
		if i >= minHeightForLeaves {
			attachments = append(attachments, trunkAttachment{x: px, y: py, z: pz})
		}
		py++
	}
	dirLength := bendLengthProv.Sample(t.random)
	for i := 0; i <= dirLength; i++ {
		if t.validTreePos(px, py, pz) {
			if err := t.placeLogAt(px, py, pz); err != nil {
				return nil, err
			}
		}
		attachments = append(attachments, trunkAttachment{x: px, y: py, z: pz})
		px += dir[0]
		pz += dir[1]
	}
	t.attachments = attachments
	return attachments, nil
}

// placeUpwardsBranchingTrunk is UpwardsBranchingTrunkPlacer.placeTrunk.
func (t *treePlacer) placeUpwardsBranchingTrunk(x, y, z int) ([]trunkAttachment, error) {
	extraBranchSteps, ok, err := t.config.TrunkPlacer.Provider("extra_branch_steps")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing extra_branch_steps")
	}
	extraBranchLength, ok, err := t.config.TrunkPlacer.Provider("extra_branch_length")
	if err != nil || !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing extra_branch_length")
	}
	branchProb, ok := t.config.TrunkPlacer.Float("place_branch_per_log_probability")
	if !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing place_branch_per_log_probability")
	}
	rawGrowThrough, ok := t.config.TrunkPlacer.Fields["can_grow_through"]
	if !ok {
		return nil, fmt.Errorf("world: upwards_branching_trunk_placer missing can_grow_through")
	}
	growThroughTbl, err := t.ensureTags().getBlockListOrTagTable(rawGrowThrough)
	if err != nil {
		return nil, err
	}

	attachments := t.attachments[:0]
	for heightPos := 0; heightPos < t.trunkHeight; heightPos++ {
		cy := y + heightPos
		placed, err := t.placeLogUpwardsBranchingTbl(x, cy, z, growThroughTbl)
		if err != nil {
			return nil, err
		}
		if placed && heightPos < t.trunkHeight-1 && t.random.NextFloat() < float32(branchProb) {
			branchDir := darkOakDirections[int(t.random.NextIntN(4))]
			branchLen := extraBranchLength.Sample(t.random)
			branchPos := max(0, branchLen-extraBranchLength.Sample(t.random)-1)
			branchSteps := extraBranchSteps.Sample(t.random)
			if err := t.placeUpwardsBranchTbl(x, cy, z, branchDir, branchPos, branchSteps, growThroughTbl, &attachments); err != nil {
				return nil, err
			}
		}
		if heightPos == t.trunkHeight-1 {
			attachments = append(attachments, trunkAttachment{x: x, y: cy + 1, z: z})
		}
	}
	t.attachments = attachments
	return attachments, nil
}

func (t *treePlacer) placeUpwardsBranch(
	x, cy, z int,
	dir [2]int,
	branchPos, branchSteps int,
	growThroughList []string,
	attachments *[]trunkAttachment,
) error {
	tags := t.ensureTags()
	var tbl *[totalBlockStates]bool
	if len(growThroughList) > 0 {
		stateByIDOnce.Do(buildStateTable)
		t2 := new([totalBlockStates]bool)
		for _, entry := range growThroughList {
			if strings.HasPrefix(entry, "#") {
				if tagTbl := getBlockTagStateTable(tags.set, entry); tagTbl != nil {
					for id := 0; id < totalBlockStates; id++ {
						if tagTbl[id] {
							t2[id] = true
						}
					}
				}
			} else {
				for _, id := range idsByName[entry] {
					if int(id) < totalBlockStates {
						t2[id] = true
					}
				}
			}
		}
		tbl = t2
	}
	return t.placeUpwardsBranchTbl(x, cy, z, dir, branchPos, branchSteps, tbl, attachments)
}

func (t *treePlacer) placeUpwardsBranchTbl(
	x, cy, z int,
	dir [2]int,
	branchPos, branchSteps int,
	growThroughTbl *[totalBlockStates]bool,
	attachments *[]trunkAttachment,
) error {
	yPos := cy + branchPos
	xPos := x
	zPos := z
	for j := branchPos; j < t.trunkHeight && branchSteps > 0; j, branchSteps = j+1, branchSteps-1 {
		if j >= 1 {
			placementY := cy + j
			xPos += dir[0]
			zPos += dir[1]
			yPos = placementY
			placed, err := t.placeLogUpwardsBranchingTbl(xPos, placementY, zPos, growThroughTbl)
			if err != nil {
				return err
			}
			if placed {
				yPos = placementY + 1
			}
			*attachments = append(*attachments, trunkAttachment{
				x: xPos,
				y: placementY,
				z: zPos,
			})
		}
	}
	if yPos-cy > 1 {
		*attachments = append(*attachments,
			trunkAttachment{x: xPos, y: yPos, z: zPos},
			trunkAttachment{x: xPos, y: yPos - 2, z: zPos},
		)
	}
	return nil
}

func (t *treePlacer) placeLogUpwardsBranchingTbl(x, y, z int, growThroughTbl *[totalBlockStates]bool) (bool, error) {
	id := t.stateAt(x, y, z)
	tags := t.ensureTags()
	if !isAirState(id) && !(int(id) < totalBlockStates && (tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0 || (growThroughTbl != nil && growThroughTbl[id]))) {
		return false, nil
	}
	prov := t.trunkProv
	if prov == nil {
		var err error
		prov, err = tags.getCompiledStateProvider(t.config.TrunkProvider.Raw)
		if err != nil {
			return false, err
		}
		t.trunkProv = prov
	}
	state, err := t.r.sampleCompiledStateProvider(t.set, prov, t.random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
	if err != nil {
		return false, err
	}
	t.r.setBlock(x, y, z, state)
	t.placements = append(t.placements, treePlacement{x: x, y: y, z: z, isLog: true})
	return true, nil
}

func (t *treePlacer) validTreePosOrGrowThrough(x, y, z int, growThroughList []string) bool {
	if t.validTreePos(x, y, z) {
		return true
	}
	return t.matchesBlockListOrTag(x, y, z, growThroughList)
}

func (t *treePlacer) matchesBlockListOrTag(x, y, z int, entries []string) bool {
	name, ok := stateByID(t.stateAt(x, y, z))
	if !ok {
		return false
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry, "#") {
			if flattenBlockTagContains(t.set, strings.TrimPrefix(entry, "#"), name.Name) {
				return true
			}
		} else if name.Name == entry {
			return true
		}
	}
	return false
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

type mangroveRootPlacerConfig struct {
	Type               string          `json:"type"`
	TrunkOffsetY       json.RawMessage `json:"trunk_offset_y"`
	RootProvider       json.RawMessage `json:"root_provider"`
	AboveRootPlacement *struct {
		AboveRootProvider        json.RawMessage `json:"above_root_provider"`
		AboveRootPlacementChance float32         `json:"above_root_placement_chance"`
	} `json:"above_root_placement"`
	MangroveRootPlacement struct {
		MaxRootWidth       int             `json:"max_root_width"`
		MaxRootLength      int             `json:"max_root_length"`
		MuddyRootsIn       json.RawMessage `json:"muddy_roots_in"`
		MuddyRootsProvider json.RawMessage `json:"muddy_roots_provider"`
		CanGrowThrough     json.RawMessage `json:"can_grow_through"`
		RandomSkewChance   float32         `json:"random_skew_chance"`
	} `json:"mangrove_root_placement"`
}

func (t *treePlacer) sampleTrunkOriginY(originY int) (int, error) {
	m, err := t.ensureTags().getMangroveRootPlacer(t.config.RootPlacer)
	if err != nil {
		return 0, err
	}
	if !m.hasTrunkOffset {
		return 0, fmt.Errorf("world: mangrove_root_placer missing trunk_offset_y")
	}
	return originY + m.trunkOffsetY.Sample(t.random), nil
}

func (t *treePlacer) placeMangroveRoots(origin worldgen.FeaturePosition, trunkOriginY int) (bool, error) {
	tags := t.ensureTags()
	m, err := tags.getMangroveRootPlacer(t.config.RootPlacer)
	if err != nil {
		return false, err
	}
	if m.fullCompileErr != nil {
		return false, m.fullCompileErr
	}
	canGrowThrough := m.canGrowThrough
	muddyRootsIn := m.muddyRootsIn
	rootProv := m.rootProv
	muddyProv := m.muddyProv
	hasAbove := m.hasAbove
	aboveProv := m.aboveProv

	canPlaceRoot := func(x, y, z int) bool {
		id := t.stateAt(x, y, z)
		if isAirState(id) {
			return true
		}
		return int(id) < totalBlockStates && (tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0 || (canGrowThrough != nil && canGrowThrough[id]))
	}

	for cy := origin.Y; cy < trunkOriginY; cy++ {
		if !canPlaceRoot(origin.X, cy, origin.Z) {
			return false, nil
		}
	}

	rootPositions := make([][3]int, 1, 32)
	rootPositions[0] = [3]int{origin.X, trunkOriginY - 1, origin.Z}
	trunkOrigin := [3]int{origin.X, trunkOriginY, origin.Z}
	maxLen := m.maxRootLength
	maxWidth := m.maxRootWidth
	skewChance := m.randomSkewChance

	var simulateRoots func(pos [3]int, dir [2]int, positions *[][3]int, layer int) bool
	simulateRoots = func(pos [3]int, dir [2]int, positions *[][3]int, layer int) bool {
		if layer == maxLen || len(*positions) > maxLen {
			return false
		}
		var potBuf [2][3]int
		nPot := t.potentialMangroveRootPositionsInto(pos, dir, trunkOrigin, maxWidth, skewChance, &potBuf)
		for i := 0; i < nPot; i++ {
			p := potBuf[i]
			if canPlaceRoot(p[0], p[1], p[2]) {
				*positions = append(*positions, p)
				if !simulateRoots(p, dir, positions, layer+1) {
					return false
				}
			}
		}
		return true
	}

	var positionsInDirBuf [32][3]int
	for _, dir := range darkOakDirections {
		startPos := [3]int{trunkOrigin[0] + dir[0], trunkOrigin[1], trunkOrigin[2] + dir[1]}
		positionsInDir := positionsInDirBuf[:0]
		if !simulateRoots(startPos, dir, &positionsInDir, 0) {
			return false, nil
		}
		rootPositions = append(rootPositions, positionsInDir...)
		rootPositions = append(rootPositions, startPos)
	}

	for _, pos := range rootPositions {
		px, py, pz := pos[0], pos[1], pos[2]
		existing := t.stateAt(px, py, pz)
		if muddyRootsIn != nil && int(existing) < totalBlockStates && muddyRootsIn[existing] {
			state, err := t.r.sampleCompiledStateProvider(t.set, muddyProv, t.random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
			if err != nil {
				return false, err
			}
			state = waterlogRootStateFromExisting(existing, state)
			t.r.setBlock(px, py, pz, state)
			t.placements = append(t.placements, treePlacement{x: px, y: py, z: pz, isRoot: true})
			continue
		}
		if !isAirState(existing) && !(int(existing) < totalBlockStates && (tags.tagFlags[existing]&(tfLeaf|tfReplaceableByTrees) != 0 || (canGrowThrough != nil && canGrowThrough[existing]))) {
			continue
		}
		state, err := t.r.sampleCompiledStateProvider(t.set, rootProv, t.random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
		if err != nil {
			return false, err
		}
		state = waterlogRootStateFromExisting(existing, state)
		t.r.setBlock(px, py, pz, state)
		t.placements = append(t.placements, treePlacement{x: px, y: py, z: pz, isRoot: true})
		if hasAbove {
			ax, ay, az := px, py+1, pz
			if t.random.NextFloat() < m.aboveChance {
				aboveExisting := t.stateAt(ax, ay, az)
				if isAirState(aboveExisting) {
					aboveState, err := t.r.sampleCompiledStateProvider(t.set, aboveProv, t.random, worldgen.FeaturePosition{X: ax, Y: ay, Z: az})
					if err != nil {
						return false, err
					}
					aboveState = waterlogRootStateFromExisting(aboveExisting, aboveState)
					t.r.setBlock(ax, ay, az, aboveState)
					t.placements = append(t.placements, treePlacement{x: ax, y: ay, z: az, isRoot: true})
				}
			}
		}
	}
	return true, nil
}

func (t *treePlacer) potentialMangroveRootPositionsInto(pos [3]int, prevDir [2]int, rootOrigin [3]int, maxRootWidth int, randomSkewChance float32, dst *[2][3]int) int {
	below := [3]int{pos[0], pos[1] - 1, pos[2]}
	nextTo := [3]int{pos[0] + prevDir[0], pos[1], pos[2] + prevDir[1]}
	width := abs(pos[0]-rootOrigin[0]) + abs(pos[1]-rootOrigin[1]) + abs(pos[2]-rootOrigin[2])
	if width > maxRootWidth-3 && width <= maxRootWidth {
		if t.random.NextFloat() < randomSkewChance {
			dst[0] = below
			dst[1] = [3]int{nextTo[0], nextTo[1] - 1, nextTo[2]}
			return 2
		}
		dst[0] = below
		return 1
	}
	if width > maxRootWidth {
		dst[0] = below
		return 1
	}
	if t.random.NextFloat() < randomSkewChance {
		dst[0] = below
		return 1
	}
	if t.random.NextBoolean() {
		dst[0] = nextTo
		return 1
	}
	dst[0] = below
	return 1
}

func waterlogRootStateFromExisting(existing, state uint16) uint16 {
	initTreeStaticTables()
	if int(state) < totalBlockStates && treeStaticFlags[state]&treeFlagHasWaterlogged != 0 {
		if wi := treeWaterlogIdx[state]; wi != 0 {
			if int(existing) < totalBlockStates && treeStaticFlags[existing]&treeFlagWaterFluid != 0 {
				return treeWaterlogVariants[wi-1][1]
			}
			return treeWaterlogVariants[wi-1][0]
		}
	}
	return state
}

func (t *treePlacer) waterlogRootState(x, y, z int, state uint16) uint16 {
	return waterlogRootStateFromExisting(t.stateAt(x, y, z), state)
}

func isWaterFluidState(id uint16) bool {
	initTreeStaticTables()
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagWaterFluid != 0
}

// floorFloat32 is Mth.floor(float): Java's narrowing cast truncates toward zero and
// saturates - NaN to 0, +Infinity to Integer.MAX_VALUE - and the -1 for negatives
// turns that into a true floor.
func floorFloat32(v float32) int {
	f := float64(v)
	switch {
	case math.IsNaN(f):
		// Java's narrowing cast gives 0 for NaN.
		return 0
	case math.IsInf(f, 1):
		return math.MaxInt32
	case math.IsInf(f, -1):
		return math.MinInt32
	case f >= math.MaxInt32:
		return math.MaxInt32
	case f <= math.MinInt32:
		return math.MinInt32
	}
	i := int(v)
	if v < 0 {
		i--
	}
	return i
}

func isWaterSourceState(id uint16) bool {
	initTreeStaticTables()
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagWaterSource != 0
}
