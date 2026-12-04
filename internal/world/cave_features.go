package world

import (
	"fmt"
	"math/bits"
	"strconv"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// cave_features.go replays the stage-9 cave decoration features that write
// into cave air before the moss/clay patches scan through it: cave vines
// (block_column), the ceiling patch's in-moss vines, the clay pools' dripleaf
// selector, and the patch vegetation proper (simple_block family).
//
// BlockColumnFeature semantics (26.1.2 bytecode):
//   - heights for ALL layers are sampled first (layer order);
//   - the allowed-placement walk starts at origin+direction and checks
//     `total` cells; on the first rejection the heights are truncated to the
//     allowed run (prioritize_tip removes from layer 0 first, keeping the
//     tip layer at the end of the run);
//   - placement starts AT the origin (the origin cell is never checked) and
//     walks direction, sampling the state provider PER BLOCK.

const (
	caveTagSupportsSmallDripleaf uint16 = 1 << iota
	caveTagSupportsVegetation
	caveTagOverridesMushroomLight
	caveTagSoulFireBase
	caveTagSupportsCrimsonRoots
	caveTagSupportsWarpedRoots
	caveTagSupportsNetherSprouts
	caveTagSupportsCrimsonFungus
	caveTagSupportsWarpedFungus
	caveTagSupportsDryVegetation
	caveTagSupportsAzalea
)

const (
	biomeFreezeHasPrecip uint8 = 1 << iota
	biomeFreezeAlwaysWarmAtSea
	biomeFreezeAlwaysColdAtSea
)

var (
	caveStaticOnce         sync.Once
	waterloggedStateTable  [totalBlockStates]uint16
	snowyVariantTable      [totalBlockStates]uint16
	isSnowLayerStateTable  [totalBlockStates]bool
	isIceOrFrostedIceTable [totalBlockStates]bool
	freezeIceStateID       uint16
	freezeIceStateOK       bool
	freezeSnow1StateID     uint16
	freezeSnow1StateOK     bool
	caveVinesAgeStates     [2][26]uint16 // [berries 0/1][age 0..25]
	caveVinesAgeStatesOK   [2][26]bool
	biomeFreezeFlags       [256]uint8
)

func initCaveStaticTables() {
	caveStaticOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		initUndergroundDecorStaticTables()

		freezeIceStateID, freezeIceStateOK = nameToStateID("minecraft:ice", nil)
		freezeSnow1StateID, freezeSnow1StateOK = nameToStateID("minecraft:snow", map[string]string{"layers": "1"})

		for b := 0; b < 2; b++ {
			bStr := "false"
			if b == 1 {
				bStr = "true"
			}
			for age := 0; age < 26; age++ {
				caveVinesAgeStates[b][age], caveVinesAgeStatesOK[b][age] = nameToStateID("minecraft:cave_vines", map[string]string{
					"age":     strconv.Itoa(age),
					"berries": bStr,
				})
			}
		}

		for id := 0; id < totalBlockStates; id++ {
			info := stateByIDTable[id]
			if info.Name == "" {
				continue
			}
			switch info.Name {
			case "minecraft:snow":
				isSnowLayerStateTable[id] = true
			case "minecraft:ice", "minecraft:frosted_ice":
				isIceOrFrostedIceTable[id] = true
			}
			if info.Properties != nil {
				if wl, has := info.Properties["waterlogged"]; has && wl == "false" {
					fixed := make(map[string]string, len(info.Properties))
					for k, v := range info.Properties {
						fixed[k] = v
					}
					fixed["waterlogged"] = "true"
					if nid, ok := nameToStateID(info.Name, fixed); ok {
						waterloggedStateTable[id] = nid
					}
				}
				if sn, has := info.Properties["snowy"]; has && sn == "false" {
					fixed := make(map[string]string, len(info.Properties))
					for k, v := range info.Properties {
						fixed[k] = v
					}
					fixed["snowy"] = "true"
					if nid, ok := nameToStateID(info.Name, fixed); ok {
						snowyVariantTable[id] = nid
					}
				}
			}
		}

		for bid := 0; bid < 256; bid++ {
			name := biomeNameByID(uint16(bid))
			if name == "" {
				continue
			}
			var flags uint8
			if worldgen.BiomeHasPrecipitation(name) {
				flags |= biomeFreezeHasPrecip
			}
			if name != "minecraft:frozen_ocean" && name != "minecraft:deep_frozen_ocean" {
				if worldgen.ColdEnoughToSnow(name) {
					flags |= biomeFreezeAlwaysColdAtSea
				} else {
					flags |= biomeFreezeAlwaysWarmAtSea
				}
			}
			biomeFreezeFlags[bid] = flags
		}
	})
}

type caveRefKind uint8

const (
	crUnknown caveRefKind = iota
	crPlaced
	crSimpleBlock
	crBlockColumn
	crSimpleRandomSelector
	crRandomBooleanSelector
	crRandomSelector
	crVegetationPatch
	crWaterloggedVegPatch
	crPointedDripstone
	crTree
	crFallenTree
	crHugeMushroom
	crCoral
	crBamboo
	crRootSystem
	crSeaPickle
	crBonusChest
	crSculkPatch
	crDripstoneCluster
	crMultifaceGrowth
	crVines
)

type caveCompiledRef struct {
	kind          caveRefKind
	featureType   string
	placedFeature string
	valid         bool

	simpleBlockCfg worldgen.SimpleBlockFeatureConfig
	blockColumnCfg worldgen.BlockColumnFeatureConfig
	simpleRandSel  worldgen.SimpleRandomSelectorConfig
	randBoolSel    worldgen.RandomBooleanSelectorConfig
	vegPatchCfg    worldgen.VegetationPatchFeatureConfig
	pointedDripCfg worldgen.PointedDripstoneFeatureConfig
	treeCfg        worldgen.TreeFeatureConfig
	fallenTreeCfg  worldgen.FallenTreeFeatureConfig
	hugeMushCfg    worldgen.HugeMushroomFeatureConfig
	probCfg        worldgen.ProbabilityFeatureConfig
	rootSysCfg     worldgen.RootSystemFeatureConfig
	countCfg       worldgen.CountFeatureConfig
	sculkPatchCfg  worldgen.SculkPatchFeatureConfig
	dripClusterCfg worldgen.DripstoneClusterFeatureConfig
	multifaceCfg   worldgen.MultifaceGrowthFeatureConfig
}

type caveFeatureCache struct {
	set            *worldgen.FeatureSet
	supportMask    [totalBlockStates]uint16
	snowCanSurvive [totalBlockStates]bool

	refMu sync.RWMutex
	refs  map[string]*caveCompiledRef
}

var (
	defaultCaveCache atomic.Pointer[caveFeatureCache]
	caveCacheMu      sync.RWMutex
	caveCacheBySet   = make(map[*worldgen.FeatureSet]*caveFeatureCache)
)

func getCaveFeatureCache(set *worldgen.FeatureSet) *caveFeatureCache {
	if set == nil {
		return nil
	}
	if c := defaultCaveCache.Load(); c != nil && c.set == set {
		return c
	}
	caveCacheMu.RLock()
	c := caveCacheBySet[set]
	caveCacheMu.RUnlock()
	if c != nil {
		return c
	}
	built := buildCaveFeatureCache(set)
	caveCacheMu.Lock()
	if existing := caveCacheBySet[set]; existing != nil {
		caveCacheMu.Unlock()
		return existing
	}
	caveCacheBySet[set] = built
	if defaultCaveCache.Load() == nil {
		defaultCaveCache.Store(built)
	}
	caveCacheMu.Unlock()
	return built
}

func buildCaveFeatureCache(set *worldgen.FeatureSet) *caveFeatureCache {
	initCaveStaticTables()
	c := &caveFeatureCache{
		set:  set,
		refs: make(map[string]*caveCompiledRef, 64),
	}
	tagDefs := [11]struct {
		tag string
		bit uint16
	}{
		{"minecraft:supports_small_dripleaf", caveTagSupportsSmallDripleaf},
		{"minecraft:supports_vegetation", caveTagSupportsVegetation},
		{"minecraft:overrides_mushroom_light_requirement", caveTagOverridesMushroomLight},
		{"minecraft:soul_fire_base_blocks", caveTagSoulFireBase},
		{"minecraft:supports_crimson_roots", caveTagSupportsCrimsonRoots},
		{"minecraft:supports_warped_roots", caveTagSupportsWarpedRoots},
		{"minecraft:supports_nether_sprouts", caveTagSupportsNetherSprouts},
		{"minecraft:supports_crimson_fungus", caveTagSupportsCrimsonFungus},
		{"minecraft:supports_warped_fungus", caveTagSupportsWarpedFungus},
		{"minecraft:supports_dry_vegetation", caveTagSupportsDryVegetation},
		{"minecraft:supports_azalea", caveTagSupportsAzalea},
	}
	for _, td := range tagDefs {
		tbl := getBlockTagStateTable(set, td.tag)
		if tbl == nil {
			continue
		}
		for id := 0; id < totalBlockStates; id++ {
			if tbl[id] {
				c.supportMask[id] |= td.bit
			}
		}
	}

	cannotSnow := getBlockTagStateTable(set, "minecraft:cannot_support_snow_layer")
	overrideSnow := getBlockTagStateTable(set, "minecraft:support_override_snow_layer")
	for id := 0; id < totalBlockStates; id++ {
		st := uint16(id)
		if isAirState(st) {
			continue
		}
		info := stateByIDTable[id]
		if info.Name == "" {
			continue
		}
		if cannotSnow[id] {
			continue
		}
		if overrideSnow[id] {
			c.snowCanSurvive[id] = true
			continue
		}
		switch info.Name {
		case "minecraft:snow":
			c.snowCanSurvive[id] = info.Properties["layers"] == "8"
			continue
		case "minecraft:powder_snow", "minecraft:scaffolding", "minecraft:cactus",
			"minecraft:chorus_plant", "minecraft:chorus_flower", "minecraft:bamboo":
			continue
		case "minecraft:frosted_ice":
			c.snowCanSurvive[id] = true
			continue
		}
		if stateFlags(st)&flagLeaves != 0 {
			c.snowCanSurvive[id] = true
			continue
		}
		c.snowCanSurvive[id] = CanBlockSupportSnowLayer(st)
	}
	return c
}

func (c *caveFeatureCache) getCompiledRef(name string) *caveCompiledRef {
	c.refMu.RLock()
	if cr, ok := c.refs[name]; ok {
		c.refMu.RUnlock()
		return cr
	}
	c.refMu.RUnlock()

	set := c.set
	cr := &caveCompiledRef{}
	configured, isConfigured := set.LookupConfigured(name)
	if !isConfigured {
		if pf, isPlaced := set.Placed[name]; isPlaced {
			cr.kind = crPlaced
			cr.placedFeature = pf.Feature
			cr.valid = true
		}
	} else {
		cr.featureType = configured.Type
		switch configured.Type {
		case "minecraft:simple_block":
			cr.kind = crSimpleBlock
			if cfg, err := set.SimpleBlock(name); err == nil {
				cr.simpleBlockCfg = cfg
				cr.valid = true
			}
		case "minecraft:block_column":
			cr.kind = crBlockColumn
			if cfg, err := set.BlockColumn(name); err == nil {
				cr.blockColumnCfg = cfg
				cr.valid = true
			}
		case "minecraft:simple_random_selector":
			cr.kind = crSimpleRandomSelector
			if cfg, err := set.SimpleRandomSelector(name); err == nil {
				cr.simpleRandSel = cfg
				cr.valid = true
			}
		case "minecraft:random_boolean_selector":
			cr.kind = crRandomBooleanSelector
			if cfg, err := set.RandomBooleanSelector(name); err == nil {
				cr.randBoolSel = cfg
				cr.valid = true
			}
		case "minecraft:random_selector":
			cr.kind = crRandomSelector
			cr.valid = true
		case "minecraft:vegetation_patch":
			cr.kind = crVegetationPatch
			if cfg, err := set.VegetationPatch(name); err == nil {
				cr.vegPatchCfg = cfg
				cr.valid = true
			}
		case "minecraft:waterlogged_vegetation_patch":
			cr.kind = crWaterloggedVegPatch
			if cfg, err := set.VegetationPatch(name); err == nil {
				cr.vegPatchCfg = cfg
				cr.valid = true
			}
		case "minecraft:pointed_dripstone":
			cr.kind = crPointedDripstone
			if cfg, err := set.PointedDripstone(name); err == nil {
				cr.pointedDripCfg = cfg
				cr.valid = true
			}
		case "minecraft:tree":
			cr.kind = crTree
			if cfg, err := set.Tree(name); err == nil {
				cr.treeCfg = cfg
				cr.valid = true
			}
		case "minecraft:fallen_tree":
			cr.kind = crFallenTree
			if cfg, err := set.FallenTree(name); err == nil {
				cr.fallenTreeCfg = cfg
				cr.valid = true
			}
		case "minecraft:huge_red_mushroom", "minecraft:huge_brown_mushroom":
			cr.kind = crHugeMushroom
			if cfg, err := set.HugeMushroom(name); err == nil {
				cr.hugeMushCfg = cfg
				cr.valid = true
			}
		case "minecraft:coral_tree", "minecraft:coral_claw", "minecraft:coral_mushroom":
			cr.kind = crCoral
			cr.valid = true
		case "minecraft:bamboo":
			cr.kind = crBamboo
			if cfg, err := set.Probability(name); err == nil {
				cr.probCfg = cfg
				cr.valid = true
			}
		case "minecraft:root_system":
			cr.kind = crRootSystem
			if cfg, err := set.RootSystem(name); err == nil {
				cr.rootSysCfg = cfg
				cr.valid = true
			}
		case "minecraft:sea_pickle":
			cr.kind = crSeaPickle
			if cfg, err := set.Count(name); err == nil {
				cr.countCfg = cfg
				cr.valid = true
			}
		case "minecraft:bonus_chest":
			cr.kind = crBonusChest
			cr.valid = true
		case "minecraft:sculk_patch":
			cr.kind = crSculkPatch
			if cfg, err := set.SculkPatch(name); err == nil {
				cr.sculkPatchCfg = cfg
				cr.valid = true
			}
		case "minecraft:dripstone_cluster":
			cr.kind = crDripstoneCluster
			if cfg, err := set.DripstoneCluster(name); err == nil {
				cr.dripClusterCfg = cfg
				cr.valid = true
			}
		case "minecraft:multiface_growth":
			cr.kind = crMultifaceGrowth
			if cfg, err := set.MultifaceGrowth(name); err == nil {
				cr.multifaceCfg = cfg
				cr.valid = true
			}
		case "minecraft:vines":
			cr.kind = crVines
			cr.valid = true
		}
	}

	c.refMu.Lock()
	if existing, ok := c.refs[name]; ok {
		c.refMu.Unlock()
		return existing
	}
	c.refs[name] = cr
	c.refMu.Unlock()
	return cr
}

// placeBlockColumn replays one block_column feature at the position.
func (r *decorationRegion) placeBlockColumn(random worldgen.RandomSource, position worldgen.FeaturePosition, config worldgen.BlockColumnFeatureConfig, set *worldgen.FeatureSet) bool {
	initCaveStaticTables()
	nLayers := len(config.Layers)
	var heightBuf [8]int
	var heights []int
	if nLayers <= len(heightBuf) {
		heights = heightBuf[:nLayers]
	} else {
		heights = make([]int, nLayers)
	}
	total := 0
	for i := 0; i < nLayers; i++ {
		h := config.Layers[i].Height.Sample(random)
		heights[i] = h
		total += h
	}
	if total == 0 {
		return false
	}
	dy := -1
	if config.Direction == "up" {
		dy = 1
	}
	if len(config.Allowed) > 0 {
		var fp *fastBlockPredicate
		if fastIdx := getFeatureSetFastIndex(set); fastIdx != nil {
			fp = fastIdx.getFastPredicate(config.Allowed)
		}
		walkY := position.Y + dy
		for i := 0; i < total; i++ {
			var ok bool
			var err error
			pos := worldgen.FeaturePosition{X: position.X, Y: walkY, Z: position.Z}
			if fp != nil {
				ok, err = r.evalFastBlockPredicate(set, fp, pos)
			} else {
				ok, err = r.testBlockPredicate(set, config.Allowed, pos)
			}
			if err != nil {
				return false
			}
			if !ok {
				blockColumnTruncate(heights, total, i, config.PrioritizeTip)
				break
			}
			walkY += dy
		}
	}
	x, y, z := position.X, position.Y, position.Z
	placed := false
	for li := 0; li < nLayers; li++ {
		h := heights[li]
		if h <= 0 {
			continue
		}
		prov := &config.Layers[li].Provider
		switch prov.Type {
		case "simple":
			state, stateOK := nameToStateID(prov.State.Name, prov.State.Properties)
			if stateOK {
				for j := 0; j < h; j++ {
					if r.setBlock(x, y, z, state) {
						placed = true
					}
					y += dy
				}
			} else {
				y += dy * h
			}
		case "weighted":
			entries := prov.Entries
			if len(entries) <= 8 {
				type wEntry struct {
					state  uint16
					ok     bool
					weight int
				}
				var wBuf [8]wEntry
				totalW := 0
				for ei, e := range entries {
					st, stOK := nameToStateID(e.State.Name, e.State.Properties)
					wBuf[ei] = wEntry{state: st, ok: stOK, weight: e.Weight}
					totalW += e.Weight
				}
				if totalW <= 0 {
					y += dy * h
					continue
				}
				wSlice := wBuf[:len(entries)]
				for j := 0; j < h; j++ {
					roll := int(random.NextIntN(int32(totalW)))
					for _, e := range wSlice {
						if roll < e.weight {
							if e.ok && r.setBlock(x, y, z, e.state) {
								placed = true
							}
							break
						}
						roll -= e.weight
					}
					y += dy
				}
				continue
			}
			for j := 0; j < h; j++ {
				chosen, ok := prov.SampleStateAt(random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
				if ok {
					if state, stateOK := nameToStateID(chosen.Name, chosen.Properties); stateOK && r.setBlock(x, y, z, state) {
						placed = true
					}
				}
				y += dy
			}
		case "randomized_int":
			if prov.Property == "age" && prov.Source != nil && prov.Source.Type == "weighted" && len(prov.Source.Entries) <= 8 {
				allCaveVines := true
				totalW := 0
				var cvBerries [8]int
				var cvWeight [8]int
				for ei, e := range prov.Source.Entries {
					if e.State.Name != "minecraft:cave_vines" {
						allCaveVines = false
						break
					}
					b := 0
					if e.State.Properties["berries"] == "true" {
						b = 1
					}
					cvBerries[ei] = b
					cvWeight[ei] = e.Weight
					totalW += e.Weight
				}
				if allCaveVines && totalW > 0 {
					nE := len(prov.Source.Entries)
					for j := 0; j < h; j++ {
						roll := int(random.NextIntN(int32(totalW)))
						berries := -1
						for ei := 0; ei < nE; ei++ {
							if roll < cvWeight[ei] {
								berries = cvBerries[ei]
								break
							}
							roll -= cvWeight[ei]
						}
						if berries >= 0 {
							val := prov.Values.Sample(random)
							if val >= 0 && val < 26 && caveVinesAgeStatesOK[berries][val] {
								if r.setBlock(x, y, z, caveVinesAgeStates[berries][val]) {
									placed = true
								}
							} else {
								bStr := "false"
								if berries == 1 {
									bStr = "true"
								}
								if state, stateOK := nameToStateID("minecraft:cave_vines", map[string]string{"age": strconv.Itoa(val), "berries": bStr}); stateOK && r.setBlock(x, y, z, state) {
									placed = true
								}
							}
						}
						y += dy
					}
					continue
				}
			}
			for j := 0; j < h; j++ {
				chosen, ok := prov.SampleStateAt(random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
				if ok {
					if state, stateOK := nameToStateID(chosen.Name, chosen.Properties); stateOK && r.setBlock(x, y, z, state) {
						placed = true
					}
				}
				y += dy
			}
		default:
			for j := 0; j < h; j++ {
				chosen, ok := prov.SampleStateAt(random, worldgen.FeaturePosition{X: x, Y: y, Z: z})
				if ok {
					if state, stateOK := nameToStateID(chosen.Name, chosen.Properties); stateOK && r.setBlock(x, y, z, state) {
						placed = true
					}
				}
				y += dy
			}
		}
	}
	return placed
}

// blockColumnTruncate mirrors BlockColumnFeature.truncate: remove `total-i`
// blocks from the layer heights, starting at layer 0 when the tip is
// prioritized (keeping the last layer) and at the last layer otherwise.
func blockColumnTruncate(heights []int, total, i int, prioritizeTip bool) {
	remaining := total - i
	step, start, limit := 1, 0, len(heights)
	if !prioritizeTip {
		step, start, limit = -1, len(heights)-1, -1
	}
	for idx := start; idx != limit && remaining > 0; idx += step {
		take := heights[idx]
		if take > remaining {
			take = remaining
		}
		remaining -= take
		heights[idx] -= take
	}
}

// placeSimpleRandomSelector replays simple_random_selector: one nextInt(size)
// draw picks a feature, placed at the same position with the same random.
func (r *decorationRegion) placeSimpleRandomSelector(random worldgen.RandomSource, position worldgen.FeaturePosition, config worldgen.SimpleRandomSelectorConfig, set *worldgen.FeatureSet) bool {
	if len(config.Features) == 0 {
		return false
	}
	pick := int(random.NextIntN(int32(len(config.Features))))
	return r.placeFeatureRef(random, position, config.Features[pick], set)
}

// placeFeatureRef runs an inline feature reference (configured feature name
// with optional inline placement modifiers) at the position.
func (r *decorationRegion) placeFeatureRef(random worldgen.RandomSource, position worldgen.FeaturePosition, ref worldgen.FeatureRef, set *worldgen.FeatureSet) bool {
	if len(ref.Placement) != 0 {
		placed := false
		inner := worldgen.FeatureRef{Name: ref.Name}
		_ = set.ForEachPlacementModifiers(ref.Name, ref.Placement, random, position, r.placementContext(nil), func(pos worldgen.FeaturePosition) error {
			if r.placeFeatureRef(random, pos, inner, set) {
				placed = true
			}
			return nil
		})
		return placed
	}
	cc := getCaveFeatureCache(set)
	cr := cc.getCompiledRef(ref.Name)
	if !cr.valid {
		if cr.featureType != "" && cr.kind == crUnknown {
			noteNotReplayed("nested:" + cr.featureType)
		}
		return false
	}
	switch cr.kind {
	case crPlaced:
		placed := false
		inner := worldgen.FeatureRef{Name: cr.placedFeature}
		_ = set.ForEachPlacementPosition(ref.Name, random, position, r.placementContext(nil), func(pos worldgen.FeaturePosition) error {
			if r.placeFeatureRef(random, pos, inner, set) {
				placed = true
			}
			return nil
		})
		return placed
	case crSimpleBlock:
		return r.placeSimpleBlockFeature(random, position, cr.simpleBlockCfg, set)
	case crBlockColumn:
		return r.placeBlockColumn(random, position, cr.blockColumnCfg, set)
	case crSimpleRandomSelector:
		return r.placeSimpleRandomSelector(random, position, cr.simpleRandSel, set)
	case crRandomBooleanSelector:
		chosen := cr.randBoolSel.FeatureFalse
		if random.NextBoolean() {
			chosen = cr.randBoolSel.FeatureTrue
		}
		return r.placeFeatureRef(random, position, chosen, set)
	case crRandomSelector:
		return r.placeTreeSelector(set, random, position, ref.Name, r.placementContext(nil)) == nil
	case crVegetationPatch:
		return r.placeVegetationPatch(random, position, cr.vegPatchCfg, set, false)
	case crWaterloggedVegPatch:
		return r.placeVegetationPatch(random, position, cr.vegPatchCfg, set, true)
	case crPointedDripstone:
		return r.placePointedDripstoneWithCache(getUndergroundDecorCache(set), random, position, cr.pointedDripCfg)
	case crTree:
		placed, err := r.placeTreeWithResult(set, random, position, cr.treeCfg)
		return err == nil && placed
	case crFallenTree:
		return r.placeFallenTree(set, random, position, cr.fallenTreeCfg) == nil
	case crHugeMushroom:
		return r.placeHugeMushroom(set, random, position, cr.featureType, cr.hugeMushCfg) == nil
	case crCoral:
		return r.placeCoralFeature(random, position, cr.featureType, set)
	case crBamboo:
		return r.placeBamboo(random, position, cr.probCfg.Probability, set)
	case crRootSystem:
		return r.placeRootSystem(random, position, cr.rootSysCfg, set)
	case crSeaPickle:
		return r.placeSeaPickle(random, position, cr.countCfg, set)
	case crBonusChest:
		return r.placeBonusChest(random, position)
	case crSculkPatch:
		return r.placeSculkPatchWithCache(getUndergroundDecorCache(set), random, position, cr.sculkPatchCfg)
	case crDripstoneCluster:
		return r.placeDripstoneClusterWithCache(getUndergroundDecorCache(set), random, position, cr.dripClusterCfg)
	case crMultifaceGrowth:
		return r.placeMultifaceGrowth(set, random, position, cr.multifaceCfg)
	case crVines:
		return r.placeVines(position)
	}
	return false
}

// placePatchVegetationFeature runs a patch's nested vegetation feature at
// the given origin (computed by the caller via patchVegetationPosition):
// VegetationPatchFeature.placeVegetation delegates to the nested placed
// feature at pos.relative(surface.opposite()) - the air cell above floor
// ground / below ceiling ground - while the waterlogged pool places INTO its
// water cells and waterlogs the placed state afterwards.
func (r *decorationRegion) placePatchVegetationFeature(random worldgen.RandomSource, origin worldgen.FeaturePosition, ref worldgen.FeatureRef, set *worldgen.FeatureSet, waterlogged bool) bool {
	if !r.placeFeatureRef(random, origin, ref, set) {
		return false
	}
	if waterlogged {
		r.waterlogStateAt(origin)
	}
	return true
}

// waterlogStateAt mirrors the waterlogged patch's post-placement fixup: if
// the state at the position has a waterlogged property set to false, flip it.
func (r *decorationRegion) waterlogStateAt(position worldgen.FeaturePosition) {
	initCaveStaticTables()
	state := r.getBlock(position.X, position.Y, position.Z)
	if int(state) < totalBlockStates {
		if id := waterloggedStateTable[state]; id != 0 {
			r.setBlock(position.X, position.Y, position.Z, id)
		}
	}
}

// patchVegetationPosition computes where a patch's nested vegetation runs:
// for plain patches the air cell opposite the surface side of the ground
// cell; for waterlogged pools the water cell itself.
func patchVegetationPosition(ground [3]int, direction int, waterlogged bool) worldgen.FeaturePosition {
	if waterlogged {
		return worldgen.FeaturePosition{X: ground[0], Y: ground[1], Z: ground[2]}
	}
	return worldgen.FeaturePosition{X: ground[0], Y: ground[1] - direction, Z: ground[2]}
}

// extendSimpleBlockSurvival: vanilla SimpleBlockFeature delegates to each
// block's canSurvive; the cave set needs small_dripleaf (clay/moss below or
// a water source in the cell itself) on top of the shared supports tag.
func (r *decorationRegion) simpleBlockCanSurvive(position worldgen.FeaturePosition, name string, set *worldgen.FeatureSet) bool {
	cc := getCaveFeatureCache(set)
	minY := r.minY()
	switch name {
	case "minecraft:small_dripleaf":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		if int(belowID) >= totalBlockStates {
			return false
		}
		mask := cc.supportMask[belowID]
		if mask&caveTagSupportsSmallDripleaf != 0 {
			return true
		}
		if mask&caveTagSupportsVegetation == 0 {
			return false
		}
		at := r.getBlock(position.X, position.Y, position.Z)
		return int(at) < totalBlockStates && sculkHasWaterSourceTable[at]
	case "minecraft:spore_blossom":
		if position.Y >= minY+r.worldHeight()-1 {
			return false
		}
		above := r.getBlock(position.X, position.Y+1, position.Z)
		return fullSolidState(above) && !isWaterState(r.getBlock(position.X, position.Y, position.Z))
	case "minecraft:brown_mushroom", "minecraft:red_mushroom":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		if int(belowID) >= totalBlockStates {
			return false
		}
		if cc.supportMask[belowID]&caveTagOverridesMushroomLight != 0 {
			return true
		}
		// In the Nether (no skylight, pre-light FEATURES step), raw brightness is 0 < 13,
		// so MushroomBlock.canSurvive falls back to mayPlaceOn -> below.isSolidRender().
		if r.isNetherRegion() {
			return sculkFaceSturdyTable[belowID]
		}
		return false
	case "minecraft:fire", "minecraft:leaf_litter":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && sculkFaceSturdyTable[belowID]
	case "minecraft:soul_fire":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSoulFireBase != 0
	case "minecraft:crimson_roots":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsCrimsonRoots != 0
	case "minecraft:warped_roots":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsWarpedRoots != 0
	case "minecraft:nether_sprouts":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsNetherSprouts != 0
	case "minecraft:crimson_fungus":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsCrimsonFungus != 0
	case "minecraft:warped_fungus":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsWarpedFungus != 0
	case "minecraft:dead_bush", "minecraft:short_dry_grass", "minecraft:tall_dry_grass":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsDryVegetation != 0
	case "minecraft:azalea", "minecraft:flowering_azalea":
		if position.Y <= minY {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		return int(belowID) < totalBlockStates && cc.supportMask[belowID]&caveTagSupportsAzalea != 0
	case "minecraft:lily_pad":
		if position.Y <= minY {
			return false
		}
		at := r.getBlock(position.X, position.Y, position.Z)
		if isWaterState(at) || isLavaState(at) {
			return false
		}
		belowID := r.getBlock(position.X, position.Y-1, position.Z)
		if isWaterState(belowID) {
			return true
		}
		return int(belowID) < totalBlockStates && isIceOrFrostedIceTable[belowID]
	case "minecraft:sugar_cane":
		return r.canSugarCaneSurvive(position, set)
	case "minecraft:cactus":
		return r.canCactusSurvive(position, set)
	case "minecraft:cactus_flower":
		return r.canCactusFlowerSurvive(position, set)
	case "minecraft:melon", "minecraft:pumpkin":
		return true
	}
	return r.canVegetationSurvive(position, name, set)
}

// placeScheduledFreezeTopLayer ports Stage 10 (TOP_LAYER_MODIFICATION)
// SnowAndFreezeFeature (minecraft:freeze_top_layer): for each column in the
// source chunk, it checks MOTION_BLOCKING height y and belowY = y - 1 against
// Biome.shouldFreeze and Biome.shouldSnow, freezing still water to ice and
// placing snow[layers=1] (plus setting snowy=true on grass_block, podzol, or
// mycelium below).
func (r *decorationRegion) placeScheduledFreezeTopLayer(seed int64) error {
	r.bindSeed(seed)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	cc := getCaveFeatureCache(set)
	if !freezeIceStateOK {
		return fmt.Errorf("missing block state for minecraft:ice")
	}
	if !freezeSnow1StateOK {
		return fmt.Errorf("missing block state for minecraft:snow[layers=1]")
	}
	iceID := freezeIceStateID
	snowID := freezeSnow1StateID
	snowSurvive := &cc.snowCanSurvive

	baseX, baseZ := int(r.sourceX)*16, int(r.sourceZ)*16
	srcChunk := r.chunkAt(r.sourceX, r.sourceZ)
	fastCol := r.exclusive && srcChunk != nil
	var srcMinY, startSec, topSec int
	if fastCol {
		srcMinY = srcChunk.minY()
		var endSec int
		startSec, endSec = srcChunk.sectionBounds()
		topSec = startSec - 1
		for si := endSec - 1; si >= startSec; si-- {
			if srcChunk.sections[si] != nil {
				topSec = si
				break
			}
		}
	}
	const snowAltThreshold = SeaLevel + 17
	const maxYExcl = MinY + WorldHeight

	// Determine uniform biome fast paths: if the 3x3 neighborhood has a single
	// biome, every column in the source chunk resolves to it without zoomQuart.
	// Even in a 1-chunk region, if the source chunk itself has a single biome,
	// interior columns (dx, dz in 2..13) cannot sample outside it.
	r.ensureSourceBiomeMask()
	uniformBiome := r.sourceUniformBiome
	var srcChunkUniformBiome int32 = -1
	if uniformBiome >= 0 {
		if fastCol && uniformBiome < 256 &&
			biomeFreezeFlags[uniformBiome]&biomeFreezeAlwaysWarmAtSea != 0 &&
			(topSec < startSec || MinY+((topSec+1)<<4) <= snowAltThreshold) {
			return nil
		}
	} else if cm, ok := r.chunkBiomeMask(r.sourceX, r.sourceZ); ok {
		totalBits := bits.OnesCount64(cm[0]) + bits.OnesCount64(cm[1]) + bits.OnesCount64(cm[2]) + bits.OnesCount64(cm[3])
		if totalBits == 1 {
			for w := 0; w < 4; w++ {
				if cm[w] != 0 {
					srcChunkUniformBiome = int32(w*64 + bits.TrailingZeros64(cm[w]))
					break
				}
			}
		}
	}

	for dx := 0; dx < 16; dx++ {
		x := baseX + dx
		innerX := dx >= 2 && dx <= 13
		for dz := 0; dz < 16; dz++ {
			z := baseZ + dz
			var y int
			if fastCol {
				y = srcMinY
				if topSec >= startSec {
					colOff := (dz << 4) | dx
				secLoop:
					for si := topSec; si >= startSec; si-- {
						sec := srcChunk.sections[si]
						if sec == nil {
							continue
						}
						secBaseY := MinY + (si << 4)
						for ly := 15; ly >= 0; ly-- {
							if blocksMotionOrFluid(sec[(ly<<8)|colOff]) {
								y = secBaseY + ly + 1
								break secLoop
							}
						}
					}
				}
			} else {
				y = r.heightAt("MOTION_BLOCKING", x, z)
			}
			var biomeID uint16
			var ok bool
			if uniformBiome >= 0 {
				biomeID, ok = uint16(uniformBiome), true
			} else if srcChunkUniformBiome >= 0 && innerX && dz >= 2 && dz <= 13 {
				biomeID, ok = uint16(srcChunkUniformBiome), true
			} else {
				biomeID, ok = r.getBiome(x, y, z)
			}
			if !ok {
				continue
			}
			var bFlags uint8
			if biomeID < 256 {
				bFlags = biomeFreezeFlags[biomeID]
			}
			belowY := y - 1
			if y <= snowAltThreshold {
				if bFlags&biomeFreezeAlwaysWarmAtSea != 0 {
					continue
				}
				if bFlags&biomeFreezeAlwaysColdAtSea != 0 {
					if belowY >= MinY && belowY < maxYExcl {
						if r.getBlock(x, belowY, z) == StateWater {
							r.setBlock(x, belowY, z, iceID)
						}
					}
					if bFlags&biomeFreezeHasPrecip != 0 && y >= MinY && y < maxYExcl && belowY >= MinY {
						at := r.getBlock(x, y, z)
						if isAirState(at) || (int(at) < totalBlockStates && isSnowLayerStateTable[at]) {
							below := r.getBlock(x, belowY, z)
							if int(below) < totalBlockStates && snowSurvive[below] {
								r.setBlock(x, y, z, snowID)
								if snowyID := snowyVariantTable[below]; snowyID != 0 {
									r.setBlock(x, belowY, z, snowyID)
								}
							}
						}
					}
					continue
				}
			}

			biome := biomeNameByID(biomeID)
			if belowY >= MinY && belowY < maxYExcl && worldgen.ColdEnoughToSnowAt(biome, x, belowY, z, SeaLevel) {
				if r.getBlock(x, belowY, z) == StateWater {
					r.setBlock(x, belowY, z, iceID)
				}
			}
			if bFlags&biomeFreezeHasPrecip != 0 && y >= MinY && y < maxYExcl && belowY >= MinY && worldgen.ColdEnoughToSnowAt(biome, x, y, z, SeaLevel) {
				at := r.getBlock(x, y, z)
				if isAirState(at) || (int(at) < totalBlockStates && isSnowLayerStateTable[at]) {
					below := r.getBlock(x, belowY, z)
					if int(below) < totalBlockStates && snowSurvive[below] {
						r.setBlock(x, y, z, snowID)
						if snowyID := snowyVariantTable[below]; snowyID != 0 {
							r.setBlock(x, belowY, z, snowyID)
						}
					}
				}
			}
		}
	}
	return nil
}

func snowLayerCanSurviveOn(below uint16, set *worldgen.FeatureSet) bool {
	if int(below) >= totalBlockStates {
		return false
	}
	cc := getCaveFeatureCache(set)
	return cc.snowCanSurvive[below]
}
