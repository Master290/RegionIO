package world

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

type netherFeatureKind uint8

const (
	nfUnknown netherFeatureKind = iota
	nfBasaltPillar
	nfDelta
	nfBasaltColumns
	nfReplaceBlobs
	nfGlowstone
	nfOre
	nfScatteredOre
	nfSpring
	nfSimpleBlock
	nfHugeFungus
	nfForestVeg
	nfWeepingVines
	nfTwistingVines
)

const (
	netherTagNylium uint8 = 1 << iota
	netherTagReplaceable
	netherTagSupportsCrimsonRoots
	netherTagSupportsWarpedRoots
	netherTagSupportsNetherSprouts
	netherTagSupportsCrimsonFungus
	netherTagSupportsWarpedFungus
)

type netherCompiledOreTarget struct {
	state       uint16
	singleState uint16
	hasSingle   bool
	table       *[totalBlockStates]bool
}

func (t *netherCompiledOreTarget) matches(st uint16) bool {
	if t.hasSingle {
		return st == t.singleState
	}
	return int(st) < totalBlockStates && t.table[st]
}

type netherCompiledFeature struct {
	placedName  string
	featureName string
	featureType string
	kind        netherFeatureKind
	isLavaSpr   bool

	oreSize      int
	oreDiscard   float64
	oreTargets   []netherCompiledOreTarget
	oreTargetsOK bool

	deltaCfg            worldgen.DeltaFeatureConfig
	deltaContentsState  uint16
	deltaRimState       uint16
	deltaContentsIsLava bool
	deltaContentsSingle uint16
	deltaContentsHasOne bool
	deltaOK             bool

	basaltColCfg worldgen.BasaltColumnsFeatureConfig

	replaceBlobsCfg     worldgen.ReplaceBlobsFeatureConfig
	replaceState        uint16
	replaceTargetSingle uint16
	replaceTargetHasOne bool
	replaceOK           bool

	springCfg   worldgen.SpringFeatureConfig
	springValid *[totalBlockStates]bool
	springState uint16
	springOK    bool

	simpleBlockCfg worldgen.SimpleBlockFeatureConfig

	hugeFungusCfg    worldgen.HugeFungusFeatureConfig
	fungusBaseSingle uint16
	fungusBaseHasOne bool
	fungusStemState  uint16
	fungusHatState   uint16
	fungusHatHasOne  bool
	fungusDecorState uint16
	fungusIsCrimson  bool
	fungusOK         bool

	forestVegCfg     worldgen.NetherForestVegetationConfig
	twistingVinesCfg worldgen.TwistingVinesFeatureConfig
}

type netherFeatureCache struct {
	set      *worldgen.FeatureSet
	tagBits  [totalBlockStates]uint8
	isBasalt [totalBlockStates]bool
	mu       sync.RWMutex
	byPlaced map[string]*netherCompiledFeature
}

var (
	defaultNetherCachePtr atomic.Pointer[netherFeatureCache]
	netherCacheMu         sync.RWMutex
	netherCacheBySet      = map[*worldgen.FeatureSet]*netherFeatureCache{}
)

func getNetherFeatureCache(set *worldgen.FeatureSet) *netherFeatureCache {
	if set == nil {
		return nil
	}
	if c := defaultNetherCachePtr.Load(); c != nil && c.set == set {
		return c
	}
	netherCacheMu.RLock()
	c := netherCacheBySet[set]
	netherCacheMu.RUnlock()
	if c != nil {
		return c
	}
	built := buildNetherFeatureCache(set)
	netherCacheMu.Lock()
	if existing := netherCacheBySet[set]; existing != nil {
		netherCacheMu.Unlock()
		return existing
	}
	netherCacheBySet[set] = built
	if defaultNetherCachePtr.Load() == nil {
		defaultNetherCachePtr.Store(built)
	}
	netherCacheMu.Unlock()
	return built
}

func buildNetherFeatureCache(set *worldgen.FeatureSet) *netherFeatureCache {
	stateByIDOnce.Do(buildStateTable)
	initDecorStaticTables()
	c := &netherFeatureCache{
		set:      set,
		byPlaced: make(map[string]*netherCompiledFeature, 64),
	}
	for _, id := range idsByName["minecraft:basalt"] {
		if int(id) < totalBlockStates {
			c.isBasalt[id] = true
		}
	}
	tagDefs := [7]struct {
		tag string
		bit uint8
	}{
		{"minecraft:nylium", netherTagNylium},
		{"minecraft:replaceable", netherTagReplaceable},
		{"minecraft:supports_crimson_roots", netherTagSupportsCrimsonRoots},
		{"minecraft:supports_warped_roots", netherTagSupportsWarpedRoots},
		{"minecraft:supports_nether_sprouts", netherTagSupportsNetherSprouts},
		{"minecraft:supports_crimson_fungus", netherTagSupportsCrimsonFungus},
		{"minecraft:supports_warped_fungus", netherTagSupportsWarpedFungus},
	}
	for _, td := range tagDefs {
		bt := getCachedBlockTag(set, td.tag)
		for name := range bt.set {
			for _, id := range idsByName[name] {
				if int(id) < totalBlockStates {
					c.tagBits[id] |= td.bit
				}
			}
		}
	}
	return c
}

func compileOreTargetsFast(set *worldgen.FeatureSet, cfg worldgen.OreFeatureConfig) ([]netherCompiledOreTarget, bool) {
	resolved, ok := resolveOreTargets(set, cfg)
	if !ok {
		return nil, false
	}
	out := make([]netherCompiledOreTarget, len(resolved))
	for i, rt := range resolved {
		ct := netherCompiledOreTarget{state: rt.state}
		if len(rt.replaceables) == 1 {
			for k := range rt.replaceables {
				ct.singleState = k
				ct.hasSingle = true
			}
		} else {
			tbl := new([totalBlockStates]bool)
			for k, v := range rt.replaceables {
				if v && int(k) < totalBlockStates {
					tbl[k] = true
				}
			}
			ct.table = tbl
		}
		out[i] = ct
	}
	return out, true
}

func (c *netherFeatureCache) getCompiled(placedName string) (*netherCompiledFeature, bool, error) {
	c.mu.RLock()
	if cf, ok := c.byPlaced[placedName]; ok {
		c.mu.RUnlock()
		return cf, cf != nil, nil
	}
	c.mu.RUnlock()

	placed, ok := c.set.Placed[placedName]
	if !ok {
		return nil, false, nil
	}
	configured, ok := c.set.LookupConfigured(placed.Feature)
	if !ok {
		return nil, false, nil
	}
	cf := &netherCompiledFeature{
		placedName:  placedName,
		featureName: placed.Feature,
		featureType: configured.Type,
		isLavaSpr:   placedName == "minecraft:spring_lava",
	}
	stateByIDOnce.Do(buildStateTable)
	switch configured.Type {
	case "minecraft:basalt_pillar":
		cf.kind = nfBasaltPillar
	case "minecraft:delta_feature":
		cf.kind = nfDelta
		cfg, err := c.set.Delta(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.deltaCfg = cfg
		cs, ok1 := nameToStateID(cfg.Contents.Name, cfg.Contents.Properties)
		rs, ok2 := nameToStateID(cfg.Rim.Name, cfg.Rim.Properties)
		if ok1 && ok2 {
			cf.deltaContentsState = cs
			cf.deltaRimState = rs
			cf.deltaContentsIsLava = cfg.Contents.Name == "minecraft:lava"
			if ids := idsByName[cfg.Contents.Name]; len(ids) == 1 {
				cf.deltaContentsSingle = ids[0]
				cf.deltaContentsHasOne = true
			}
			cf.deltaOK = true
		}
	case "minecraft:basalt_columns":
		cf.kind = nfBasaltColumns
		cfg, err := c.set.BasaltColumns(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.basaltColCfg = cfg
	case "minecraft:netherrack_replace_blobs":
		cf.kind = nfReplaceBlobs
		cfg, err := c.set.ReplaceBlobs(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.replaceBlobsCfg = cfg
		if rs, ok := nameToStateID(cfg.State.Name, cfg.State.Properties); ok {
			cf.replaceState = rs
			if ids := idsByName[cfg.Target.Name]; len(ids) == 1 {
				cf.replaceTargetSingle = ids[0]
				cf.replaceTargetHasOne = true
			}
			cf.replaceOK = true
		}
	case "minecraft:glowstone_blob":
		cf.kind = nfGlowstone
	case "minecraft:ore":
		cf.kind = nfOre
		cfg, err := c.set.Ore(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.oreSize = cfg.Size
		cf.oreDiscard = cfg.DiscardAirExposure
		cf.oreTargets, cf.oreTargetsOK = compileOreTargetsFast(c.set, cfg)
	case "minecraft:scattered_ore":
		cf.kind = nfScatteredOre
		cfg, err := c.set.ScatteredOre(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.oreSize = cfg.Size
		cf.oreDiscard = cfg.DiscardAirExposure
		cf.oreTargets, cf.oreTargetsOK = compileOreTargetsFast(c.set, cfg)
	case "minecraft:spring_feature":
		cf.kind = nfSpring
		cfg, err := c.set.Spring(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.springCfg = cfg
		validMap := blockSetStateIDs(c.set, cfg.ValidBlocks)
		tbl := new([totalBlockStates]bool)
		for id, v := range validMap {
			if v && int(id) < totalBlockStates {
				tbl[id] = true
			}
		}
		cf.springValid = tbl
		if st, ok := springStateID(cfg.State); ok {
			cf.springState = st
			cf.springOK = true
		}
	case "minecraft:simple_block":
		cf.kind = nfSimpleBlock
		cfg, err := c.set.SimpleBlock(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.simpleBlockCfg = cfg
	case "minecraft:huge_fungus":
		cf.kind = nfHugeFungus
		cfg, err := c.set.HugeFungus(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.hugeFungusCfg = cfg
		if ids := idsByName[cfg.ValidBaseBlock.Name]; len(ids) == 1 {
			cf.fungusBaseSingle = ids[0]
			cf.fungusBaseHasOne = true
		}
		stem, ok1 := nameToStateID(cfg.StemState.Name, cfg.StemState.Properties)
		hat, ok2 := nameToStateID(cfg.HatState.Name, cfg.HatState.Properties)
		decor, ok3 := nameToStateID(cfg.DecorState.Name, cfg.DecorState.Properties)
		if !ok3 {
			decor = StateShroomlight
		}
		if ok1 && ok2 {
			cf.fungusStemState = stem
			cf.fungusHatState = hat
			cf.fungusDecorState = decor
			cf.fungusIsCrimson = cfg.HatState.Name == "minecraft:nether_wart_block"
			if ids := idsByName[cfg.HatState.Name]; len(ids) == 1 {
				cf.fungusHatHasOne = true
			}
			cf.fungusOK = true
		}
	case "minecraft:nether_forest_vegetation":
		cf.kind = nfForestVeg
		cfg, err := c.set.NetherForestVegetation(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.forestVegCfg = cfg
	case "minecraft:weeping_vines":
		cf.kind = nfWeepingVines
	case "minecraft:twisting_vines":
		cf.kind = nfTwistingVines
		cfg, err := c.set.TwistingVines(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.twistingVinesCfg = cfg
	default:
		cf.kind = nfUnknown
	}

	c.mu.Lock()
	c.byPlaced[placedName] = cf
	c.mu.Unlock()
	return cf, true, nil
}

type netherStructurePlan struct {
	bastions []*JigsawStart
	forts    []*NetherFortressStart
	fossils  []*NetherFossilStub
	portals  []netherPortalEntry
}

type netherPortalEntry struct {
	stub   *RuinedPortalStub
	center [2]int32
}

func collectNetherStructurePlan(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, targetX, targetZ int32) netherStructurePlan {
	var plan netherStructurePlan
	if od == nil || sets == nil {
		return plan
	}
	const complexRadius = 8
	for sx := targetX - complexRadius; sx <= targetX+complexRadius; sx++ {
		for sz := targetZ - complexRadius; sz <= targetZ+complexRadius; sz++ {
			stub, ok := FindStructureSetStart(od, sets, "minecraft:nether_complexes", seed, sx, sz)
			if !ok || stub == nil {
				continue
			}
			switch stub.StructureName {
			case "minecraft:fortress":
				if fort := BuildNetherFortressStart(seed, sx, sz); fort != nil {
					plan.forts = append(plan.forts, fort)
				}
			case "minecraft:bastion_remnant":
				jStart, cached := getCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz)
				if !cached {
					if def := sets.Structures["minecraft:bastion_remnant"]; def != nil {
						var err error
						jStart, err = BuildJigsawStart(od, sets, def, seed, sx, sz, nil)
						if err != nil {
							jStart = nil
						}
					}
					putCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz, jStart)
				}
				if jStart != nil {
					plan.bastions = append(plan.bastions, jStart)
				}
			}
		}
	}
	for sx := targetX - 5; sx <= targetX+5; sx++ {
		for sz := targetZ - 5; sz <= targetZ+5; sz++ {
			if stub := NetherFossilGenerationPoint(od, sets, seed, sx, sz); stub != nil {
				plan.fossils = append(plan.fossils, stub)
			}
		}
	}
	for sx := targetX - 5; sx <= targetX+5; sx++ {
		for sz := targetZ - 5; sz <= targetZ+5; sz++ {
			stub, err := RuinedPortalGenerationPoint(od, sets, seed, sx, sz)
			if err != nil || stub == nil {
				continue
			}
			if cx, cz, ok := ruinedPortalCenterChunk(stub); ok {
				plan.portals = append(plan.portals, netherPortalEntry{
					stub:   stub,
					center: [2]int32{cx, cz},
				})
			}
		}
	}
	return plan
}

func ruinedPortalCenterChunk(stub *RuinedPortalStub) (int32, int32, bool) {
	if stub == nil {
		return 0, 0, false
	}
	_, size, err := loadTemplateCached(stub.Template)
	if err != nil {
		return 0, 0, false
	}
	pivot := [3]int{size[0] / 2, 0, size[2] / 2}
	mirror := stub.Mirror
	if mirror == "" {
		mirror = "none"
	}
	minX, _, minZ, maxX, _, maxZ := boundingBoxOf(size, mirror, stub.Rotation, pivot, stub.X, stub.Y, stub.Z)
	centerX := minX + (maxX-minX+1)/2
	centerZ := minZ + (maxZ-minZ+1)/2
	return int32(centerX >> 4), int32(centerZ >> 4), true
}

func (p *netherStructurePlan) placeSurfaceStructuresInChunk(r *decorationRegion, seed int64, cx, cz int32) {
	if p == nil || r == nil {
		return
	}
	if len(p.bastions) > 0 {
		chunkBox := msChunkBox(cx, cz)
		var hitBuf [8]*JigsawStart
		hitting := hitBuf[:0]
		for _, b := range p.bastions {
			if b.Box.intersects(chunkBox) {
				hitting = append(hitting, b)
			}
		}
		if len(hitting) > 0 {
			PlaceJigsawStartsForChunk(r, hitting, "minecraft:bastion_remnant", surfaceStructuresStep, seed, cx, cz)
		}
	}
	key := [2]int32{cx, cz}
	for _, entry := range p.portals {
		if entry.center == key {
			_ = PlaceRuinedPortalPiece(r, entry.stub, seed, cx, cz)
		}
	}
}

func (p *netherStructurePlan) placeUndergroundStructuresInChunk(r *decorationRegion, seed int64, cx, cz int32) {
	if p == nil || r == nil {
		return
	}
	c := r.chunkAt(cx, cz)
	if c == nil {
		return
	}
	for _, fort := range p.forts {
		PlaceNetherFortress(c, fort, cx, cz)
	}
	for _, stub := range p.fossils {
		PlaceNetherFossilInRegion(r, stub, seed, cx, cz)
	}
}

type netherStageRunner struct {
	r              *decorationRegion
	set            *worldgen.FeatureSet
	cache          *netherFeatureCache
	nb             *netherBlockIDs
	random         *worldgen.WorldgenRandom
	stage          int
	feat           *netherCompiledFeature
	biomeMask      [4]uint64
	hasMask        bool
	oreVisitedBits [256]uint64
	oreSphereBuf   [64]oreSphere
}

func (sr *netherStageRunner) biomeAllows(pos worldgen.FeaturePosition) bool {
	if sr.hasMask {
		return sr.r.biomeAllowsMask(sr.biomeMask, pos)
	}
	return sr.r.biomeAllowsFeature(sr.set, sr.feat.placedName, sr.stage, pos)
}

func (sr *netherStageRunner) visit(pos worldgen.FeaturePosition) error {
	return sr.r.placeNetherCompiledFeature(sr.set, sr.cache, sr.nb, sr.random, sr.feat, sr.stage, pos, &sr.oreVisitedBits, &sr.oreSphereBuf)
}

func (r *decorationRegion) hasSourceNeighborhoodFast(sourceX, sourceZ int32) bool {
	for cx := sourceX - 1; cx <= sourceX+1; cx++ {
		for cz := sourceZ - 1; cz <= sourceZ+1; cz++ {
			if r.chunkAt(cx, cz) == nil {
				return false
			}
		}
	}
	return true
}

// replayNetherDecoration replays Vanilla 26.1.2 Nether decoration across the
// target chunk's source neighborhood using FeatureSorter stage indices and exact
// per-feature placement chains, followed by post-processing and fast_lava springs.
func (r *decorationRegion) replayNetherDecoration(od *worldgen.OverworldDensity, seed int64, targetX, targetZ int32, sources []decorationSource) error {
	r.bindSeed(seed)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return err
	}

	var sourcesBuf [25]decorationSource
	var netherSources []decorationSource
	if len(sources) == 0 || sameDecorationSources(sources, decorationSources(targetX, targetZ)) {
		netherSources = sourcesBuf[:0]
		for dx := int32(-2); dx <= 2; dx++ {
			for dz := int32(-2); dz <= 2; dz++ {
				sx, sz := targetX+dx, targetZ+dz
				if r.hasSourceNeighborhoodFast(sx, sz) {
					netherSources = append(netherSources, decorationSource{X: sx, Z: sz})
				}
			}
		}
	} else {
		netherSources = make([]decorationSource, 0, len(sources))
		for _, src := range sources {
			if r.hasSourceNeighborhoodFast(src.X, src.Z) {
				netherSources = append(netherSources, src)
			}
		}
	}

	if len(netherSources) == 0 {
		// Fallback for small test regions without full 3x3 neighborhoods.
		if err := r.placeScheduledStructures(od, seed, targetX, targetZ); err != nil {
			return err
		}
		nreg := &netherRegion{centerX: targetX, centerZ: targetZ, chunkMap: r.chunks}
		for _, src := range sources {
			if c := r.chunkAt(src.X, src.Z); c != nil {
				decorateNetherRegionSource(nreg, src.X, src.Z, seed, extractNetherChunkBiomes(c, od))
			}
		}
		return nil
	}

	plan := collectNetherStructurePlan(od, sets, seed, targetX, targetZ)
	hasStructures := len(plan.bastions) > 0 || len(plan.forts) > 0 || len(plan.fossils) > 0 || len(plan.portals) > 0
	if hasStructures {
		var outerBuf [64][2]int32
		outerChunks := outerBuf[:0]
		if r.gridSizeX > 0 && len(r.grid) <= 64 {
			var inSrc [64]bool
			gMinX, gMinZ, gSizeX, gSizeZ := r.gridMinX, r.gridMinZ, r.gridSizeX, r.gridSizeZ
			for _, src := range netherSources {
				ux := uint32(src.X - gMinX)
				uz := uint32(src.Z - gMinZ)
				if ux < uint32(gSizeX) && uz < uint32(gSizeZ) {
					inSrc[int(ux)*int(gSizeZ)+int(uz)] = true
				}
			}
			for ux := int32(0); ux < gSizeX; ux++ {
				for uz := int32(0); uz < gSizeZ; uz++ {
					idx := int(ux)*int(gSizeZ) + int(uz)
					if r.grid[idx] != nil && !inSrc[idx] {
						outerChunks = append(outerChunks, [2]int32{gMinX + ux, gMinZ + uz})
					}
				}
			}
		} else {
			inSources := make(map[[2]int32]bool, len(netherSources))
			for _, src := range netherSources {
				inSources[[2]int32{src.X, src.Z}] = true
			}
			for key := range r.chunks {
				if !inSources[key] {
					outerChunks = append(outerChunks, key)
				}
			}
			sort.Slice(outerChunks, func(i, j int) bool {
				if outerChunks[i][0] != outerChunks[j][0] {
					return outerChunks[i][0] < outerChunks[j][0]
				}
				return outerChunks[i][1] < outerChunks[j][1]
			})
		}
		for _, key := range outerChunks {
			plan.placeSurfaceStructuresInChunk(r, seed, key[0], key[1])
			plan.placeUndergroundStructuresInChunk(r, seed, key[0], key[1])
		}
	}

	cache := getNetherFeatureCache(set)
	fastIdx := getFeatureSetFastIndex(set)
	nb := loadNetherBlocks()
	runner := netherStageRunner{
		r:     r,
		set:   set,
		cache: cache,
		nb:    nb,
	}
	context := r.placementContext(runner.biomeAllows)
	visitFn := runner.visit

	for _, src := range netherSources {
		if err := r.setSource(src.X, src.Z); err != nil {
			return err
		}
		random, decorationSeed := worldgen.DecorationRandom(seed, int(src.X), int(src.Z))
		runner.random = random
		origin := worldgen.FeaturePosition{X: int(src.X) << 4, Y: r.genMinY(), Z: int(src.Z) << 4}

		if err := r.placeScheduledNetherStageFast(set, cache, fastIdx, nb, &runner, context, visitFn, random, decorationSeed, origin, 2); err != nil {
			return err
		}
		if hasStructures {
			plan.placeSurfaceStructuresInChunk(r, seed, src.X, src.Z)
		}
		if err := r.placeScheduledNetherStageFast(set, cache, fastIdx, nb, &runner, context, visitFn, random, decorationSeed, origin, 4); err != nil {
			return err
		}
		if hasStructures {
			plan.placeUndergroundStructuresInChunk(r, seed, src.X, src.Z)
		}
		if err := r.placeScheduledNetherStageFast(set, cache, fastIdx, nb, &runner, context, visitFn, random, decorationSeed, origin, 7); err != nil {
			return err
		}
		if err := r.placeScheduledNetherStageFast(set, cache, fastIdx, nb, &runner, context, visitFn, random, decorationSeed, origin, 9); err != nil {
			return err
		}
	}

	r.runPostProcessing(set)
	r.flushScheduledSprings()
	return nil
}

func (r *decorationRegion) placeScheduledNetherStage(set *worldgen.FeatureSet, seed int64, stage int) error {
	cache := getNetherFeatureCache(set)
	fastIdx := getFeatureSetFastIndex(set)
	nb := loadNetherBlocks()
	random, decorationSeed := worldgen.DecorationRandom(seed, int(r.sourceX), int(r.sourceZ))
	origin := worldgen.FeaturePosition{X: int(r.sourceX) << 4, Y: r.genMinY(), Z: int(r.sourceZ) << 4}
	runner := netherStageRunner{
		r:      r,
		set:    set,
		cache:  cache,
		nb:     nb,
		random: random,
	}
	context := r.placementContext(runner.biomeAllows)
	return r.placeScheduledNetherStageFast(set, cache, fastIdx, nb, &runner, context, runner.visit, random, decorationSeed, origin, stage)
}

func (r *decorationRegion) placeScheduledNetherStageFast(
	set *worldgen.FeatureSet,
	cache *netherFeatureCache,
	fastIdx *featureSetFastIndex,
	nb *netherBlockIDs,
	runner *netherStageRunner,
	context worldgen.PlacementContext,
	visitFn func(worldgen.FeaturePosition) error,
	random *worldgen.WorldgenRandom,
	decorationSeed int64,
	origin worldgen.FeaturePosition,
	stage int,
) error {
	schedule, err := r.scheduledFeaturesWithSet(set, stage)
	if err != nil {
		return err
	}
	runner.stage = stage

	for _, scheduled := range schedule {
		cf, ok, err := cache.getCompiled(scheduled.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		random.SetFeatureSeed(decorationSeed, scheduled.Index, stage)
		mask, hasMask := fastIdx.featureBiomeMask(stage, scheduled.Name)
		if cf.isLavaSpr {
			if err := r.forEachVeryBiasedNetherSpring(set, cf, mask, hasMask, stage, random, origin); err != nil {
				return err
			}
			continue
		}

		runner.feat = cf
		runner.biomeMask = mask
		runner.hasMask = hasMask
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, visitFn); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) forEachVeryBiasedNetherSpring(
	set *worldgen.FeatureSet,
	cf *netherCompiledFeature,
	mask [4]uint64,
	hasMask bool,
	stage int,
	random *worldgen.WorldgenRandom,
	origin worldgen.FeaturePosition,
) error {
	const (
		count = 20
		inner = 8
	)
	lo := r.genMinY()
	hi := lo + r.genHeight() - 1 - inner
	for i := 0; i < count; i++ {
		x := origin.X + int(random.NextIntN(16))
		z := origin.Z + int(random.NextIntN(16))
		v5 := springMthNextInt(random, lo+inner, hi)
		v6 := springMthNextInt(random, lo, v5-1)
		y := springMthNextInt(random, lo, v6-1+inner)
		pos := worldgen.FeaturePosition{X: x, Y: y, Z: z}
		if hasMask {
			if !r.biomeAllowsMask(mask, pos) {
				continue
			}
		} else if !r.biomeAllowsFeature(set, cf.placedName, stage, pos) {
			continue
		}
		if err := r.placeNetherSpringFast(cf, pos); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) placeNetherSpringFast(cf *netherCompiledFeature, position worldgen.FeaturePosition) error {
	if !cf.springOK {
		return fmt.Errorf("world: spring state %q is not a known block state", cf.springCfg.State.Name)
	}
	valid := cf.springValid
	x, y, z := position.X, position.Y, position.Z
	up := r.getBlock(x, y+1, z)
	if int(up) >= totalBlockStates || !valid[up] {
		return nil
	}
	down := r.getBlock(x, y-1, z)
	if cf.springCfg.RequiresBlockBelow && (int(down) >= totalBlockStates || !valid[down]) {
		return nil
	}
	self := r.getBlock(x, y, z)
	if !isAirState(self) && (int(self) >= totalBlockStates || !valid[self]) {
		return nil
	}
	rock, holes := 0, 0
	// Check (-1,0,0), (1,0,0), (0,0,-1), (0,0,1), (0,-1,0) — down is already read above!
	if int(down) < totalBlockStates && valid[down] {
		rock++
	}
	if isAirState(down) {
		holes++
	}
	w := r.getBlock(x-1, y, z)
	if int(w) < totalBlockStates && valid[w] {
		rock++
	}
	if isAirState(w) {
		holes++
	}
	e := r.getBlock(x+1, y, z)
	if int(e) < totalBlockStates && valid[e] {
		rock++
	}
	if isAirState(e) {
		holes++
	}
	n := r.getBlock(x, y, z-1)
	if int(n) < totalBlockStates && valid[n] {
		rock++
	}
	if isAirState(n) {
		holes++
	}
	s := r.getBlock(x, y, z+1)
	if int(s) < totalBlockStates && valid[s] {
		rock++
	}
	if isAirState(s) {
		holes++
	}
	if rock != cf.springCfg.RockCount || holes != cf.springCfg.HoleCount {
		return nil
	}
	if r.setBlock(x, y, z, cf.springState) {
		r.recordScheduledSpring(x, y, z)
	}
	return nil
}

func (r *decorationRegion) placeNetherCompiledFeature(
	set *worldgen.FeatureSet,
	cache *netherFeatureCache,
	nb *netherBlockIDs,
	random *worldgen.WorldgenRandom,
	cf *netherCompiledFeature,
	stage int,
	pos worldgen.FeaturePosition,
	oreVisitedBits *[256]uint64,
	oreSphereBuf *[64]oreSphere,
) error {
	switch cf.kind {
	case nfBasaltPillar:
		r.placeNetherBasaltPillar(random, pos)
	case nfDelta:
		r.placeNetherDeltaFeatureFast(nb, random, pos, cf)
	case nfBasaltColumns:
		r.placeNetherBasaltColumnsFast(cache, nb, random, pos, cf.basaltColCfg)
	case nfReplaceBlobs:
		r.placeNetherReplaceBlobsFast(random, pos, cf)
	case nfGlowstone:
		r.placeNetherGlowstoneBlobFast(cache, random, pos)
	case nfOre:
		if cf.oreTargetsOK {
			r.placeNetherOreEllipsoid(random, pos.X, pos.Y, pos.Z, cf.oreSize, cf.oreDiscard, cf.oreTargets, oreVisitedBits, oreSphereBuf)
		}
	case nfScatteredOre:
		if cf.oreTargetsOK {
			r.placeNetherScatteredOreFast(random, pos, cf.oreSize, cf.oreDiscard, cf.oreTargets)
		}
	case nfSpring:
		return r.placeNetherSpringFast(cf, pos)
	case nfSimpleBlock:
		r.placeSimpleBlockFeature(random, pos, cf.simpleBlockCfg, set)
	case nfHugeFungus:
		r.placeNetherHugeFungusFast(set, cache, nb, random, pos, cf)
	case nfForestVeg:
		r.placeNetherForestVegetationFast(set, cache, random, pos, cf.forestVegCfg)
	case nfWeepingVines:
		r.placeNetherWeepingVinesFast(nb, random, pos)
	case nfTwistingVines:
		r.placeNetherTwistingVinesFast(nb, random, pos, cf.twistingVinesCfg)
	default:
		noteNotReplayed(fmt.Sprintf("nether_stage%d:%s", stage, cf.featureType))
	}
	return nil
}

func (r *decorationRegion) placeNetherConfiguredFeature(set *worldgen.FeatureSet, random worldgen.RandomSource, featureName, featureType string, stage int, pos worldgen.FeaturePosition) error {
	switch featureType {
	case "minecraft:basalt_pillar":
		r.placeNetherBasaltPillar(random, pos)
	case "minecraft:delta_feature":
		cfg, err := set.Delta(featureName)
		if err != nil {
			return err
		}
		r.placeNetherDeltaFeature(random, pos, cfg)
	case "minecraft:basalt_columns":
		cfg, err := set.BasaltColumns(featureName)
		if err != nil {
			return err
		}
		r.placeNetherBasaltColumns(random, pos, cfg)
	case "minecraft:netherrack_replace_blobs":
		cfg, err := set.ReplaceBlobs(featureName)
		if err != nil {
			return err
		}
		r.placeNetherReplaceBlobs(random, pos, cfg)
	case "minecraft:glowstone_blob":
		r.placeNetherGlowstoneBlob(random, pos)
	case "minecraft:ore":
		cfg, err := set.Ore(featureName)
		if err != nil {
			return err
		}
		if targets, ok := resolveOreTargets(set, cfg); ok {
			placeOreEllipsoidRegion(r, random, pos.X, pos.Y, pos.Z, cfg.Size, cfg.DiscardAirExposure, targets)
		}
	case "minecraft:scattered_ore":
		cfg, err := set.ScatteredOre(featureName)
		if err != nil {
			return err
		}
		if targets, ok := resolveOreTargets(set, cfg); ok {
			r.placeNetherScatteredOre(random, pos, cfg.Size, cfg.DiscardAirExposure, targets)
		}
	case "minecraft:spring_feature":
		cfg, err := set.Spring(featureName)
		if err != nil {
			return err
		}
		return r.placeSpring(set, pos, cfg)
	case "minecraft:simple_block":
		cfg, err := set.SimpleBlock(featureName)
		if err != nil {
			return err
		}
		r.placeSimpleBlockFeature(random, pos, cfg, set)
	case "minecraft:huge_fungus":
		cfg, err := set.HugeFungus(featureName)
		if err != nil {
			return err
		}
		r.placeNetherHugeFungus(set, random, pos, cfg)
	case "minecraft:nether_forest_vegetation":
		cfg, err := set.NetherForestVegetation(featureName)
		if err != nil {
			return err
		}
		r.placeNetherForestVegetation(set, random, pos, cfg)
	case "minecraft:weeping_vines":
		r.placeNetherWeepingVines(random, pos)
	case "minecraft:twisting_vines":
		cfg, err := set.TwistingVines(featureName)
		if err != nil {
			return err
		}
		r.placeNetherTwistingVines(random, pos, cfg)
	default:
		noteNotReplayed(fmt.Sprintf("nether_stage%d:%s", stage, featureType))
	}
	return nil
}

func (r *decorationRegion) placeNetherBasaltPillar(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) || isAirState(r.getBlock(pos.X, pos.Y+1, pos.Z)) {
		return false
	}
	minY := r.minY()
	maxYExcl := minY + r.worldHeight()
	cy := pos.Y
	north, south, west, east := true, true, true, true
	for isAirState(r.getBlock(pos.X, cy, pos.Z)) {
		if cy < minY || cy >= maxYExcl {
			return true
		}
		r.setBlock(pos.X, cy, pos.Z, StateBasalt)
		if north {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X, cy, pos.Z-1, StateBasalt)
			} else {
				north = false
			}
		}
		if south {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X, cy, pos.Z+1, StateBasalt)
			} else {
				south = false
			}
		}
		if west {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X-1, cy, pos.Z, StateBasalt)
			} else {
				west = false
			}
		}
		if east {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X+1, cy, pos.Z, StateBasalt)
			} else {
				east = false
			}
		}
		cy--
	}
	cy++
	if random.NextBoolean() {
		r.setBlock(pos.X, cy, pos.Z-1, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X, cy, pos.Z+1, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X-1, cy, pos.Z, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X+1, cy, pos.Z, StateBasalt)
	}
	cy--

	for dx := -3; dx < 4; dx++ {
		for dz := -3; dz < 4; dz++ {
			mag := abs(dx) * abs(dz)
			if int(random.NextIntN(10)) >= 10-mag {
				continue
			}
			px, py, pz := pos.X+dx, cy, pos.Z+dz
			rem := 3
			for isAirState(r.getBlock(px, py-1, pz)) {
				py--
				rem--
				if rem <= 0 {
					break
				}
			}
			if !isAirState(r.getBlock(px, py-1, pz)) {
				r.setBlock(px, py, pz, StateBasalt)
			}
		}
	}
	return true
}

func deltaCannotReplaceBlock(st uint16) bool {
	nb := loadNetherBlocks()
	return int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st]
}

func deltaRegionIsClearFast(r *decorationRegion, nb *netherBlockIDs, x, y, z int, contentsIsLava bool, contentsHasOne bool, contentsSingle uint16, contentsName string) bool {
	if r.exclusive && r.boundsReady && y > r.cachedMinY && y+1 < r.cachedMaxY {
		lx, lz := x&15, z&15
		if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
			c := r.chunkAt(int32(x>>4), int32(z>>4))
			if c == nil {
				return false
			}
			st := c.getBlock(lx, y, lz)
			if contentsIsLava {
				if int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0 {
					return false
				}
			} else if contentsHasOne {
				if st == contentsSingle {
					return false
				}
			} else if blockNameEquals(st, contentsName) {
				return false
			}
			if int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st] {
				return false
			}
			if !isAirState(c.getBlock(lx, y+1, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx, y-1, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx, y, lz-1)) {
				return false
			}
			if isAirState(c.getBlock(lx, y, lz+1)) {
				return false
			}
			if isAirState(c.getBlock(lx-1, y, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx+1, y, lz)) {
				return false
			}
			return true
		}
	}
	st := r.getBlock(x, y, z)
	if contentsIsLava {
		if int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0 {
			return false
		}
	} else if contentsHasOne {
		if st == contentsSingle {
			return false
		}
	} else if blockNameEquals(st, contentsName) {
		return false
	}
	if int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st] {
		return false
	}
	if !isAirState(r.getBlock(x, y+1, z)) {
		return false
	}
	if isAirState(r.getBlock(x, y-1, z)) {
		return false
	}
	if isAirState(r.getBlock(x, y, z-1)) {
		return false
	}
	if isAirState(r.getBlock(x, y, z+1)) {
		return false
	}
	if isAirState(r.getBlock(x-1, y, z)) {
		return false
	}
	if isAirState(r.getBlock(x+1, y, z)) {
		return false
	}
	return true
}

func deltaRegionIsClear(r *decorationRegion, x, y, z int, contentsBlockName string) bool {
	return deltaRegionIsClearFast(r, loadNetherBlocks(), x, y, z, contentsBlockName == "minecraft:lava", false, 0, contentsBlockName)
}

func (r *decorationRegion) placeNetherDeltaFeatureFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	if !cf.deltaOK {
		return false
	}
	cfg := cf.deltaCfg
	spawnRim := random.NextDouble() < 0.9
	rimX, rimZ := 0, 0
	if spawnRim {
		rimX = cfg.RimSize.Sample(random)
		rimZ = cfg.RimSize.Sample(random)
	}
	hasRim := spawnRim && rimX != 0 && rimZ != 0
	radX := cfg.Size.Sample(random)
	radZ := cfg.Size.Sample(random)
	maxRad := max(radX, radZ)
	placed := false
	ox, oy, oz := pos.X, pos.Y, pos.Z
	contentsIsLava := cf.deltaContentsIsLava
	contentsHasOne := cf.deltaContentsHasOne
	contentsSingle := cf.deltaContentsSingle
	contentsName := cfg.Contents.Name
	contentsState := cf.deltaContentsState
	rimState := cf.deltaRimState

	// Inline withinManhattan(ox, oy, oz, radX, 0, radZ) stopping at dist <= maxRad.
	for dist := 0; dist <= maxRad; dist++ {
		limX := min(radX, dist)
		for dx := -limX; dx <= limX; dx++ {
			dz := dist - abs(dx)
			if dz > radZ {
				continue
			}
			px := ox + dx
			pz := oz + dz
			if deltaRegionIsClearFast(r, nb, px, oy, pz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
				if hasRim {
					placed = true
					r.setBlock(px, oy, pz, rimState)
				}
				ix, iz := px+rimX, pz+rimZ
				if deltaRegionIsClearFast(r, nb, ix, oy, iz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
					placed = true
					r.setBlock(ix, oy, iz, contentsState)
				}
			}
			if dz != 0 {
				pz = oz - dz
				if deltaRegionIsClearFast(r, nb, px, oy, pz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
					if hasRim {
						placed = true
						r.setBlock(px, oy, pz, rimState)
					}
					ix, iz := px+rimX, pz+rimZ
					if deltaRegionIsClearFast(r, nb, ix, oy, iz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
						placed = true
						r.setBlock(ix, oy, iz, contentsState)
					}
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherDeltaFeature(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.DeltaFeatureConfig) bool {
	contentsState, ok := nameToStateID(cfg.Contents.Name, cfg.Contents.Properties)
	if !ok {
		return false
	}
	rimState, ok := nameToStateID(cfg.Rim.Name, cfg.Rim.Properties)
	if !ok {
		return false
	}
	cf := netherCompiledFeature{
		deltaCfg:            cfg,
		deltaContentsState:  contentsState,
		deltaRimState:       rimState,
		deltaContentsIsLava: cfg.Contents.Name == "minecraft:lava",
		deltaOK:             true,
	}
	return r.placeNetherDeltaFeatureFast(loadNetherBlocks(), random, pos, &cf)
}

func basaltColumnCannotPlaceOn(st uint16) bool {
	nb := loadNetherBlocks()
	return int(st) < len(nb.basaltCannotPlaceOn) && nb.basaltCannotPlaceOn[st]
}

func isLavaStateFast(st uint16) bool {
	return int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0
}

func (r *decorationRegion) placeNetherBasaltColumnsFast(cache *netherFeatureCache, nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.BasaltColumnsFeatureConfig) bool {
	if !r.boundsReady {
		r.initBounds()
	}
	seaLevel := NetherDimensionType.SeaLevel
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	minYPlus1 := minY + 1
	maxY := maxYExcl - 1
	cannotPlaceOn := nb.basaltCannotPlaceOn
	cannotLen := len(cannotPlaceOn)

	st0 := r.getBlock(pos.X, pos.Y, pos.Z)
	if !(isAirState(st0) || (isLavaStateFast(st0) && pos.Y <= seaLevel)) {
		return false
	}
	below0 := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if isAirState(below0) || (int(below0) < cannotLen && cannotPlaceOn[below0]) {
		return false
	}

	h := cfg.Height.Sample(random)
	clustered := random.NextFloat() < 0.9
	limit := min(h, 8)
	count := 15
	if clustered {
		limit = min(h, 5)
		count = 50
	}
	placed := false
	span := int32(2*limit + 1)
	exclusive := r.exclusive

	for i := 0; i < count; i++ {
		px := pos.X - limit + int(random.NextIntN(span))
		py := pos.Y + int(random.NextIntN(1))
		pz := pos.Z - limit + int(random.NextIntN(span))
		colH := h - (abs(px-pos.X) + abs(py-pos.Y) + abs(pz-pos.Z))
		if colH < 0 {
			continue
		}
		reach := cfg.Reach.Sample(random)
		for gz := pz - reach; gz <= pz+reach; gz++ {
			cz := int32(gz >> 4)
			lz := gz & 15
			dzSrc := cz - r.sourceZ
			inZ := dzSrc >= -1 && dzSrc <= 1
			for gx := px - reach; gx <= px+reach; gx++ {
				dist := abs(gx-px) + abs(gz-pz)
				cx := int32(gx >> 4)
				lx := gx & 15
				chunk := r.chunkAt(cx, cz)

				getCol := func(y int) uint16 {
					if y < minY || y >= maxYExcl || chunk == nil {
						return StateAir
					}
					if exclusive {
						return chunk.getBlock(lx, y, lz)
					}
					return chunk.GetBlock(lx, y, lz)
				}

				startSt := getCol(py)
				var sy int
				var ok bool
				if isAirState(startSt) || (isLavaStateFast(startSt) && py <= seaLevel) {
					// findSurface(gx, py, gz, dist)
					y := py
					d := dist
					curSt := startSt
					for y > minYPlus1 && d > 0 {
						d--
						belowSt := getCol(y - 1)
						if (isAirState(curSt) || (isLavaStateFast(curSt) && y <= seaLevel)) &&
							!isAirState(belowSt) && !(int(belowSt) < cannotLen && cannotPlaceOn[belowSt]) {
							sy, ok = y, true
							break
						}
						curSt = belowSt
						y--
					}
				} else {
					// findAir(gx, py, gz, dist)
					y := py
					d := dist
					curSt := startSt
					for y <= maxY && d > 0 {
						d--
						if int(curSt) < cannotLen && cannotPlaceOn[curSt] {
							break
						}
						if isAirState(curSt) {
							sy, ok = y, true
							break
						}
						y++
						if d > 0 && y <= maxY {
							curSt = getCol(y)
						}
					}
				}
				if !ok {
					continue
				}
				dxSrc := cx - r.sourceX
				canWrite := chunk != nil && inZ && dxSrc >= -1 && dxSrc <= 1
				rem := colH - dist/2
				cy := sy
				for rem >= 0 {
					st := getCol(cy)
					if isAirState(st) || (isLavaStateFast(st) && cy <= seaLevel) {
						if canWrite && cy >= minY && cy < maxYExcl {
							if r.hasSetBlockTrace && traceSetBlock(gx, cy, gz) {
								fmt.Printf("SETBLOCK (%d,%d,%d) -> %s by source (%d,%d)\n", gx, cy, gz, stateLabel(StateBasalt), r.sourceX, r.sourceZ)
								dumpTraceStack()
							}
							if len(chunk.blockEntities) != 0 {
								clearOverwrittenBlockEntity(chunk, gx, cy, gz, StateBasalt)
							}
							if exclusive {
								setChunkBlockExclusive(chunk, lx, cy, lz, StateBasalt)
							} else {
								chunk.SetBlock(lx, cy, lz, StateBasalt)
							}
						}
						cy++
						placed = true
					} else if cache != nil && int(st) < totalBlockStates && cache.isBasalt[st] {
						cy++
					} else if cache == nil && blockNameEquals(st, "minecraft:basalt") {
						cy++
					} else {
						break
					}
					rem--
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherBasaltColumns(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.BasaltColumnsFeatureConfig) bool {
	set, _ := worldgen.LoadFeatureSet()
	return r.placeNetherBasaltColumnsFast(getNetherFeatureCache(set), loadNetherBlocks(), random, pos, cfg)
}

func (r *decorationRegion) placeNetherReplaceBlobsFast(random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	if !cf.replaceOK {
		return false
	}
	if !r.boundsReady {
		r.initBounds()
	}
	cfg := cf.replaceBlobsCfg
	replaceState := cf.replaceState
	targetHasOne := cf.replaceTargetHasOne
	targetSingle := cf.replaceTargetSingle
	targetName := cfg.Target.Name

	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	minYPlus1 := minY + 1
	maxY := maxYExcl - 1
	cy := min(max(pos.Y, minYPlus1), maxY)

	// Column search down from cy using single chunk lookup.
	colChunk := r.chunkAt(int32(pos.X>>4), int32(pos.Z>>4))
	if colChunk == nil {
		return false
	}
	lx, lz := pos.X&15, pos.Z&15
	exclusive := r.exclusive
	found := false
	for cy > minYPlus1 {
		var st uint16
		if exclusive {
			st = colChunk.getBlock(lx, cy, lz)
		} else {
			st = colChunk.GetBlock(lx, cy, lz)
		}
		if targetHasOne {
			if st == targetSingle {
				found = true
				break
			}
		} else if blockNameEquals(st, targetName) {
			found = true
			break
		}
		cy--
	}
	if !found {
		return false
	}
	rx := cfg.Radius.Sample(random)
	ry := cfg.Radius.Sample(random)
	rz := cfg.Radius.Sample(random)
	maxR := max(rx, max(ry, rz))
	placed := false
	ox, oy, oz := pos.X, cy, pos.Z

	// Inline withinManhattan(ox, oy, oz, rx, ry, rz) stopping at dist <= maxR.
	for dist := 0; dist <= maxR; dist++ {
		limX := min(rx, dist)
		for dx := -limX; dx <= limX; dx++ {
			remX := dist - abs(dx)
			limY := min(ry, remX)
			px := ox + dx
			for dy := -limY; dy <= limY; dy++ {
				dz := remX - abs(dy)
				if dz > rz {
					continue
				}
				py := oy + dy
				if py < minY || py >= maxYExcl {
					continue
				}
				pz := oz + dz
				st := r.getBlock(px, py, pz)
				if targetHasOne {
					if st == targetSingle {
						r.setBlock(px, py, pz, replaceState)
						placed = true
					}
				} else if blockNameEquals(st, targetName) {
					r.setBlock(px, py, pz, replaceState)
					placed = true
				}
				if dz != 0 {
					pz = oz - dz
					st = r.getBlock(px, py, pz)
					if targetHasOne {
						if st == targetSingle {
							r.setBlock(px, py, pz, replaceState)
							placed = true
						}
					} else if blockNameEquals(st, targetName) {
						r.setBlock(px, py, pz, replaceState)
						placed = true
					}
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherReplaceBlobs(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.ReplaceBlobsFeatureConfig) bool {
	replaceState, ok := nameToStateID(cfg.State.Name, cfg.State.Properties)
	if !ok {
		return false
	}
	stateByIDOnce.Do(buildStateTable)
	cf := netherCompiledFeature{
		replaceBlobsCfg: cfg,
		replaceState:    replaceState,
		replaceOK:       true,
	}
	if ids := idsByName[cfg.Target.Name]; len(ids) == 1 {
		cf.replaceTargetSingle = ids[0]
		cf.replaceTargetHasOne = true
	}
	return r.placeNetherReplaceBlobsFast(random, pos, &cf)
}

func (r *decorationRegion) placeNetherGlowstoneBlobFast(cache *netherFeatureCache, random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) {
		return false
	}
	above := r.getBlock(pos.X, pos.Y+1, pos.Z)
	isBasalt := false
	if cache != nil && int(above) < totalBlockStates {
		isBasalt = cache.isBasalt[above]
	} else {
		isBasalt = blockNameEquals(above, "minecraft:basalt")
	}
	if above != StateNetherrack && !isBasalt && above != StateBlackstone {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, StateGlowstone)
	exclusive := r.exclusive && r.boundsReady
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	for i := 0; i < 1500; i++ {
		px := pos.X + int(random.NextIntN(8)) - int(random.NextIntN(8))
		py := pos.Y - int(random.NextIntN(12))
		pz := pos.Z + int(random.NextIntN(8)) - int(random.NextIntN(8))
		if exclusive && py > minY && py+1 < maxYExcl {
			lx, lz := px&15, pz&15
			if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
				c := r.chunkAt(int32(px>>4), int32(pz>>4))
				if c == nil || !isAirState(c.getBlock(lx, py, lz)) {
					continue
				}
				neighbors := 0
				if c.getBlock(lx, py-1, lz) == StateGlowstone {
					neighbors++
				}
				if c.getBlock(lx, py+1, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx, py, lz-1) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx, py, lz+1) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx-1, py, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx+1, py, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors == 1 {
					r.setBlock(px, py, pz, StateGlowstone)
				}
				continue
			}
		}
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		if r.getBlock(px, py-1, pz) == StateGlowstone {
			neighbors++
		}
		if r.getBlock(px, py+1, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px, py, pz-1) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px, py, pz+1) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px-1, py, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px+1, py, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors == 1 {
			r.setBlock(px, py, pz, StateGlowstone)
		}
	}
	return true
}

func (r *decorationRegion) placeNetherGlowstoneBlob(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	set, _ := worldgen.LoadFeatureSet()
	return r.placeNetherGlowstoneBlobFast(getNetherFeatureCache(set), random, pos)
}

func (r *decorationRegion) netherOreExposedToAir(x, y, z int) bool {
	if r.exclusive && r.boundsReady && y > r.cachedMinY && y+1 < r.cachedMaxY {
		lx, lz := x&15, z&15
		if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
			c := r.chunkAt(int32(x>>4), int32(z>>4))
			if c == nil {
				return true
			}
			return isAirState(c.getBlock(lx+1, y, lz)) ||
				isAirState(c.getBlock(lx-1, y, lz)) ||
				isAirState(c.getBlock(lx, y+1, lz)) ||
				isAirState(c.getBlock(lx, y-1, lz)) ||
				isAirState(c.getBlock(lx, y, lz+1)) ||
				isAirState(c.getBlock(lx, y, lz-1))
		}
	}
	return isAirState(r.getBlock(x+1, y, z)) ||
		isAirState(r.getBlock(x-1, y, z)) ||
		isAirState(r.getBlock(x, y+1, z)) ||
		isAirState(r.getBlock(x, y-1, z)) ||
		isAirState(r.getBlock(x, y, z+1)) ||
		isAirState(r.getBlock(x, y, z-1))
}

func (r *decorationRegion) netherOreHeightGate(originX, originY, originZ, size int) bool {
	extent := float64(size) / 8.0
	cols := int(math.Ceil(extent))
	span := int(math.Ceil((float64(size)/16.0*2.0 + 1.0) / 2.0))
	minX := originX - cols - span
	minY := originY - 2 - span
	minZ := originZ - cols - span
	maxX := minX + 2*(cols+span)
	maxZ := minZ + 2*(cols+span)
	defaultMinY := r.minY()
	for x := minX; x <= maxX; x++ {
		cx := int32(x >> 4)
		lx := x & 15
		for z := minZ; z <= maxZ; z++ {
			frozen := r.topYAt(cx, int32(z>>4))
			height := defaultMinY
			if frozen != nil {
				height = int(frozen.floor[(z&15)*16+lx])
			}
			if minY <= height {
				return true
			}
		}
	}
	return false
}

func (r *decorationRegion) placeNetherOreEllipsoid(random worldgen.RandomSource, originX, originY, originZ, size int, discard float64, targets []netherCompiledOreTarget, visitedScratch *[256]uint64, sphereScratch *[64]oreSphere) {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)
	if !r.netherOreHeightGate(originX, originY, originZ, size) {
		return
	}
	var spheres []oreSphere
	if sphereScratch != nil {
		spheres = buildOreSpheresInto(random, setup, sphereScratch[:0])
	} else {
		spheres = buildOreSpheresFrom(random, setup)
	}

	const maxBitsetWords = 256
	boxMinX, boxMaxX := math.MaxInt, math.MinInt
	boxMinY, boxMaxY := math.MaxInt, math.MinInt
	boxMinZ, boxMaxZ := math.MaxInt, math.MinInt
	hasValid := false
	for _, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		hasValid = true
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		if minX < boxMinX {
			boxMinX = minX
		}
		if maxX > boxMaxX {
			boxMaxX = maxX
		}
		if minY < boxMinY {
			boxMinY = minY
		}
		if maxY > boxMaxY {
			boxMaxY = maxY
		}
		if minZ < boxMinZ {
			boxMinZ = minZ
		}
		if maxZ > boxMaxZ {
			boxMaxZ = maxZ
		}
	}
	if !hasValid {
		return
	}

	if !r.boundsReady {
		r.initBounds()
	}
	rMinY := r.cachedMinY
	rMaxYExcl := r.cachedMaxY
	fastChunk := r.exclusive && r.uniformBounds && !r.hasSetBlockTrace
	singleTarget := len(targets) == 1
	var t0 netherCompiledOreTarget
	if singleTarget {
		t0 = targets[0]
	}
	t0State := t0.state
	t0HasSingle := t0.hasSingle
	t0Single := t0.singleState
	t0Table := t0.table
	t0PostProcess := singleTarget && (t0State == StateMagmaBlock || t0State == StateSoulSand)
	netherReg := r.netherRegion

	spanX := boxMaxX - boxMinX + 1
	spanY := boxMaxY - boxMinY + 1
	spanZ := boxMaxZ - boxMinZ + 1
	totalCells := spanX * spanY * spanZ
	if totalCells > 0 && totalCells <= maxBitsetWords*64 {
		visitedBits := visitedScratch
		if visitedBits == nil {
			visitedBits = new([maxBitsetWords]uint64)
		} else {
			words := (totalCells + 63) >> 6
			clear(visitedBits[:words])
		}
		srcMinX, srcMaxX := r.sourceX-1, r.sourceX+1
		srcMinZ, srcMaxZ := r.sourceZ-1, r.sourceZ+1

		for _, sphere := range spheres {
			rad := sphere.radius
			if rad < 0 {
				continue
			}
			sx, sy, sz := sphere.x, sphere.y, sphere.z
			minX, maxX := int(math.Floor(sx-rad)), int(math.Floor(sx+rad))
			minY, maxY := int(math.Floor(sy-rad)), int(math.Floor(sy+rad))
			minZ, maxZ := int(math.Floor(sz-rad)), int(math.Floor(sz+rad))
			if minY < rMinY {
				minY = rMinY
			}
			if maxY >= rMaxYExcl {
				maxY = rMaxYExcl - 1
			}
			if minY > maxY {
				continue
			}
			useSqrtY := maxY-minY > 4
			useSqrtZ := maxZ-minZ > 4
			for x := minX; x <= maxX; x++ {
				dx := (float64(x) + 0.5 - sx) / rad
				dx2 := dx * dx
				if dx2 >= 1 {
					continue
				}
				xBase := (x - boxMinX) * spanY
				cx := int32(x >> 4)
				lx := x & 15
				inX := cx >= srcMinX && cx <= srcMaxX

				yLo, yHi := minY, maxY
				if useSqrtY {
					halfY := math.Sqrt(1.0-dx2) * rad
					if lo := int(math.Floor(sy-halfY-0.5)) - 1; lo > yLo {
						yLo = lo
					}
					if hi := int(math.Ceil(sy+halfY-0.5)) + 1; hi < yHi {
						yHi = hi
					}
				}
				for y := yLo; y <= yHi; y++ {
					dy := (float64(y) + 0.5 - sy) / rad
					dxy2 := dx2 + dy*dy
					if dxy2 >= 1 {
						continue
					}
					xyBase := (xBase + (y - boxMinY)) * spanZ
					si := (y - MinY) >> 4
					ly := y & 15
					lyOff := ly<<8 | lx

					zLo, zHi := minZ, maxZ
					safeZLo, safeZHi := maxZ+1, minZ-1
					if useSqrtZ {
						halfZ := math.Sqrt(1.0-dxy2) * rad
						if lo := int(math.Floor(sz-halfZ-0.5)) - 1; lo > zLo {
							zLo = lo
						}
						if hi := int(math.Ceil(sz+halfZ-0.5)) + 1; hi < zHi {
							zHi = hi
						}
						safeZLo = zLo + 2
						safeZHi = zHi - 2
					}

					var lastCZ int32 = math.MinInt32
					var lastChunk *Chunk
					var lastSec *[sectionVol]uint16

					for z := zLo; z <= zHi; z++ {
						if z < safeZLo || z > safeZHi {
							dz := (float64(z) + 0.5 - sz) / rad
							if dxy2+dz*dz >= 1 {
								continue
							}
						}
						idx := xyBase + (z - boxMinZ)
						word, mask := idx>>6, uint64(1)<<(uint(idx)&63)
						if visitedBits[word]&mask != 0 {
							continue
						}
						visitedBits[word] |= mask

						if fastChunk && singleTarget {
							cz := int32(z >> 4)
							if cz != lastCZ {
								lastCZ = cz
								lastChunk = r.chunkAt(cx, cz)
								if lastChunk != nil {
									lastSec = lastChunk.sections[si]
								} else {
									lastSec = nil
								}
							}
							var current uint16
							cellIdx := lyOff | (z&15)<<4
							if lastSec != nil {
								current = lastSec[cellIdx]
							}
							if t0HasSingle {
								if current != t0Single {
									continue
								}
							} else if int(current) >= totalBlockStates || !t0Table[current] {
								continue
							}
							if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
								continue
							}
							if !inX || cz < srcMinZ || cz > srcMaxZ || lastChunk == nil {
								continue
							}
							if len(lastChunk.blockEntities) != 0 {
								clearOverwrittenBlockEntity(lastChunk, x, y, z, t0State)
							}
							if lastSec == nil {
								if t0State != StateAir {
									lastSec = new([sectionVol]uint16)
									lastChunk.sections[si] = lastSec
									lastSec[cellIdx] = t0State
									lastChunk.lightReady = false
									lastChunk.lightValidated = false
								}
							} else if lastSec[cellIdx] != t0State {
								lastSec[cellIdx] = t0State
								lastChunk.lightReady = false
								lastChunk.lightValidated = false
							}
							if t0PostProcess {
								if !netherReg {
									r.markForPostProcessing(x, y+1, z)
								} else {
									var above uint16
									if ly < 15 && lastSec != nil {
										above = lastSec[cellIdx+256]
									} else {
										above = r.getBlock(x, y+1, z)
									}
									if int(above) < totalBlockStates && decorPostProcessKind[above] != ppKindNone {
										r.markForPostProcessing(x, y+1, z)
									}
								}
							}
							continue
						}

						current := r.getBlock(x, y, z)
						if singleTarget {
							if (t0HasSingle && current == t0Single) || (!t0HasSingle && int(current) < totalBlockStates && t0Table[current]) {
								if shouldSkipAirCheck(random, discard) || !r.netherOreExposedToAir(x, y, z) {
									r.setBlock(x, y, z, t0State)
								}
							}
						} else {
							for i := range targets {
								if !targets[i].matches(current) {
									continue
								}
								if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
									continue
								}
								r.setBlock(x, y, z, targets[i].state)
								break
							}
						}
					}
				}
			}
		}
		return
	}

	visited := make(map[[3]int]bool)
	for _, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		if minY < rMinY {
			minY = rMinY
		}
		if maxY >= rMaxYExcl {
			maxY = rMaxYExcl - 1
		}
		for x := minX; x <= maxX; x++ {
			dx := (float64(x) + 0.5 - sphere.x) / sphere.radius
			dx2 := dx * dx
			if dx2 >= 1 {
				continue
			}
			for y := minY; y <= maxY; y++ {
				dy := (float64(y) + 0.5 - sphere.y) / sphere.radius
				dxy2 := dx2 + dy*dy
				if dxy2 >= 1 {
					continue
				}
				for z := minZ; z <= maxZ; z++ {
					dz := (float64(z) + 0.5 - sphere.z) / sphere.radius
					position := [3]int{x, y, z}
					if dxy2+dz*dz >= 1 || visited[position] {
						continue
					}
					visited[position] = true
					current := r.getBlock(x, y, z)
					for i := range targets {
						if !targets[i].matches(current) {
							continue
						}
						if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
							continue
						}
						r.setBlock(x, y, z, targets[i].state)
						break
					}
				}
			}
		}
	}
}

func javaMathRoundFloat(f float32) int {
	return int(math.Floor(float64(f) + 0.5))
}

func (r *decorationRegion) placeNetherScatteredOreFast(random worldgen.RandomSource, pos worldgen.FeaturePosition, size int, discard float64, targets []netherCompiledOreTarget) bool {
	count := int(random.NextIntN(int32(size + 1)))
	for i := 0; i < count; i++ {
		dist := min(i, 7)
		px := pos.X + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		py := pos.Y + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		pz := pos.Z + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		current := r.getBlock(px, py, pz)
		for j := range targets {
			if !targets[j].matches(current) {
				continue
			}
			if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(px, py, pz) {
				continue
			}
			r.setBlock(px, py, pz, targets[j].state)
			break
		}
	}
	return true
}

func (r *decorationRegion) placeNetherScatteredOre(random worldgen.RandomSource, pos worldgen.FeaturePosition, size int, discard float64, targets []resolvedOreTarget) bool {
	count := int(random.NextIntN(int32(size + 1)))
	for i := 0; i < count; i++ {
		dist := min(i, 7)
		px := pos.X + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		py := pos.Y + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		pz := pos.Z + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		current := r.getBlock(px, py, pz)
		for _, target := range targets {
			if !canPlaceOreBlock(current, target, discard, random, func() bool {
				return r.netherOreExposedToAir(px, py, pz)
			}) {
				continue
			}
			r.setBlock(px, py, pz, target.state)
			break
		}
	}
	return true
}

func (r *decorationRegion) placeNetherHugeFungusFast(set *worldgen.FeatureSet, cache *netherFeatureCache, nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	cfg := cf.hugeFungusCfg
	below := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if cf.fungusBaseHasOne {
		if below != cf.fungusBaseSingle {
			return false
		}
	} else if !blockNameEquals(below, cfg.ValidBaseBlock.Name) {
		return false
	}
	height := 4 + int(random.NextIntN(10))
	if random.NextIntN(12) == 0 {
		height *= 2
	}
	if !cfg.Planted && pos.Y+height+1 >= r.genHeight() {
		return false
	}
	huge := !cfg.Planted && random.NextFloat() < 0.06
	r.setBlock(pos.X, pos.Y, pos.Z, StateAir)

	if !cf.fungusOK {
		return false
	}
	stemState := cf.fungusStemState
	hatState := cf.fungusHatState
	decorState := cf.fungusDecorState
	isCrimson := cf.fungusIsCrimson
	hatHasOne := cf.fungusHatHasOne
	hatName := cfg.HatState.Name
	hasPlantPred := len(cfg.ReplaceableBlocks) > 0

	isReplaceable := func(x, y, z int, allowPlant bool) bool {
		st := r.getBlock(x, y, z)
		if isAirState(st) {
			return true
		}
		if cache != nil && int(st) < totalBlockStates && cache.tagBits[st]&netherTagReplaceable != 0 {
			return true
		}
		if cache == nil {
			if info, ok := stateByID(st); ok && flattenBlockTagContains(set, "minecraft:replaceable", info.Name) {
				return true
			}
		}
		if allowPlant && hasPlantPred {
			ok, err := r.testBlockPredicate(set, cfg.ReplaceableBlocks, worldgen.FeaturePosition{X: x, Y: y, Z: z})
			return err == nil && ok
		}
		return false
	}

	// placeStem
	rad := 0
	if huge {
		rad = 1
	}
	for dx := -rad; dx <= rad; dx++ {
		for dz := -rad; dz <= rad; dz++ {
			corner := huge && abs(dx) == rad && abs(dz) == rad
			for dy := 0; dy < height; dy++ {
				px, py, pz := pos.X+dx, pos.Y+dy, pos.Z+dz
				if isReplaceable(px, py, pz, true) {
					if corner {
						if random.NextFloat() < 0.1 {
							r.setBlock(px, py, pz, stemState)
						}
					} else {
						r.setBlock(px, py, pz, stemState)
					}
				}
			}
		}
	}

	// placeHat
	hatHeight := min(int(random.NextIntN(int32(1+height/3)))+5, height)
	startY := height - hatHeight
	for dy := startY; dy <= height; dy++ {
		radius := 1
		if dy < height-int(random.NextIntN(3)) {
			radius = 2
		}
		if hatHeight > 8 && dy < startY+4 {
			radius = 3
		}
		if huge {
			radius++
		}
		lower := dy < startY+3
		for dx := -radius; dx <= radius; dx++ {
			edgeX := dx == -radius || dx == radius
			for dz := -radius; dz <= radius; dz++ {
				edgeZ := dz == -radius || dz == radius
				inner := !edgeX && !edgeZ && dy != height
				corner := edgeX && edgeZ
				px, py, pz := pos.X+dx, pos.Y+dy, pos.Z+dz
				if !isReplaceable(px, py, pz, false) {
					continue
				}
				if lower {
					if !inner {
						r.placeNetherFungusHatDropBlockFast(nb, random, px, py, pz, hatState, hatHasOne, hatName, isCrimson)
					}
				} else if inner {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.1
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.1, 0.2, vineChance)
				} else if corner {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.083
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.01, 0.7, vineChance)
				} else {
					vineChance := float32(0)
					if isCrimson {
						vineChance = 0.07
					}
					r.placeNetherFungusHatBlockFast(nb, random, px, py, pz, hatState, decorState, 0.0005, 0.98, vineChance)
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) placeNetherHugeFungus(set *worldgen.FeatureSet, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.HugeFungusFeatureConfig) bool {
	stateByIDOnce.Do(buildStateTable)
	cf := netherCompiledFeature{
		hugeFungusCfg: cfg,
	}
	if ids := idsByName[cfg.ValidBaseBlock.Name]; len(ids) == 1 {
		cf.fungusBaseSingle = ids[0]
		cf.fungusBaseHasOne = true
	}
	stem, ok1 := nameToStateID(cfg.StemState.Name, cfg.StemState.Properties)
	hat, ok2 := nameToStateID(cfg.HatState.Name, cfg.HatState.Properties)
	decor, ok3 := nameToStateID(cfg.DecorState.Name, cfg.DecorState.Properties)
	if !ok3 {
		decor = StateShroomlight
	}
	if ok1 && ok2 {
		cf.fungusStemState = stem
		cf.fungusHatState = hat
		cf.fungusDecorState = decor
		cf.fungusIsCrimson = cfg.HatState.Name == "minecraft:nether_wart_block"
		if ids := idsByName[cfg.HatState.Name]; len(ids) == 1 {
			cf.fungusHatHasOne = true
		}
		cf.fungusOK = true
	}
	return r.placeNetherHugeFungusFast(set, getNetherFeatureCache(set), loadNetherBlocks(), random, pos, &cf)
}

func (r *decorationRegion) placeNetherFungusHatBlockFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int, hatState, decorState uint16, decorChance, hatChance, vineChance float32) {
	if random.NextFloat() < decorChance {
		r.setBlock(x, y, z, decorState)
	} else if random.NextFloat() < hatChance {
		r.setBlock(x, y, z, hatState)
		if random.NextFloat() < vineChance {
			r.tryPlaceNetherFungusWeepingVinesFast(nb, random, x, y, z)
		}
	}
}

func (r *decorationRegion) placeNetherFungusHatDropBlockFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int, hatState uint16, hatHasOne bool, hatName string, isCrimson bool) {
	below := r.getBlock(x, y-1, z)
	isHat := false
	if hatHasOne {
		isHat = below == hatState
	} else {
		isHat = blockNameEquals(below, hatName)
	}
	if isHat {
		r.setBlock(x, y, z, hatState)
	} else if float64(random.NextFloat()) < 0.15 {
		r.setBlock(x, y, z, hatState)
		if isCrimson && random.NextIntN(11) == 0 {
			r.tryPlaceNetherFungusWeepingVinesFast(nb, random, x, y, z)
		}
	}
}

func (r *decorationRegion) tryPlaceNetherFungusWeepingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z int) {
	if !isAirState(r.getBlock(x, y-1, z)) {
		return
	}
	length := springMthNextInt(random, 1, 5)
	if random.NextIntN(7) == 0 {
		length *= 2
	}
	r.placeNetherWeepingVinesColumnFast(nb, random, x, y-1, z, length, 23, 25)
}

func (r *decorationRegion) placeNetherWeepingVinesColumnFast(nb *netherBlockIDs, random worldgen.RandomSource, x, y, z, length, minAge, maxAge int) {
	cy := y
	for i := 0; i <= length; i++ {
		if isAirState(r.getBlock(x, cy, z)) {
			if i == length || !isAirState(r.getBlock(x, cy-1, z)) {
				age := min(max(springMthNextInt(random, minAge, maxAge), 0), 25)
				r.setBlock(x, cy, z, nb.weepingVines[age])
				break
			}
			r.setBlock(x, cy, z, nb.weepingVinesPlant)
		}
		cy--
	}
}

func (r *decorationRegion) placeNetherForestVegetationFast(set *worldgen.FeatureSet, cache *netherFeatureCache, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.NetherForestVegetationConfig) bool {
	belowID := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if cache != nil {
		if int(belowID) >= totalBlockStates || cache.tagBits[belowID]&netherTagNylium == 0 {
			return false
		}
	} else {
		below, ok := stateByID(belowID)
		if !ok || !flattenBlockTagContains(set, "minecraft:nylium", below.Name) {
			return false
		}
	}
	minY := r.minY()
	maxY := minY + r.worldHeight() - 1
	if pos.Y < minY+1 || pos.Y+1 > maxY {
		return false
	}
	placed := 0
	sw := int32(cfg.SpreadWidth)
	sh := int32(cfg.SpreadHeight)
	total := cfg.SpreadWidth * cfg.SpreadWidth
	for i := 0; i < total; i++ {
		px := pos.X + int(random.NextIntN(sw)) - int(random.NextIntN(sw))
		py := pos.Y + int(random.NextIntN(sh)) - int(random.NextIntN(sh))
		pz := pos.Z + int(random.NextIntN(sw)) - int(random.NextIntN(sw))
		targetPos := worldgen.FeaturePosition{X: px, Y: py, Z: pz}
		chosen, ok := cfg.StateProvider.SampleStateAt(random, targetPos)
		if !ok || !isAirState(r.getBlock(px, py, pz)) || py <= minY {
			continue
		}
		if cache != nil {
			below := r.getBlock(px, py-1, pz)
			var needBit uint8
			switch chosen.Name {
			case "minecraft:crimson_roots":
				needBit = netherTagSupportsCrimsonRoots
			case "minecraft:warped_roots":
				needBit = netherTagSupportsWarpedRoots
			case "minecraft:nether_sprouts":
				needBit = netherTagSupportsNetherSprouts
			case "minecraft:crimson_fungus":
				needBit = netherTagSupportsCrimsonFungus
			case "minecraft:warped_fungus":
				needBit = netherTagSupportsWarpedFungus
			}
			if needBit != 0 {
				if int(below) >= totalBlockStates || cache.tagBits[below]&needBit == 0 {
					continue
				}
			} else if !r.simpleBlockCanSurvive(targetPos, chosen.Name, set) {
				continue
			}
		} else if !r.simpleBlockCanSurvive(targetPos, chosen.Name, set) {
			continue
		}
		if len(chosen.Properties) == 0 {
			if stID, ok := defaultByName[chosen.Name]; ok {
				r.setBlock(px, py, pz, stID)
				placed++
				continue
			}
		}
		if stID, ok := nameToStateID(chosen.Name, chosen.Properties); ok {
			r.setBlock(px, py, pz, stID)
			placed++
		}
	}
	return placed > 0
}

func (r *decorationRegion) placeNetherForestVegetation(set *worldgen.FeatureSet, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.NetherForestVegetationConfig) bool {
	return r.placeNetherForestVegetationFast(set, getNetherFeatureCache(set), random, pos, cfg)
}

func (r *decorationRegion) placeNetherWeepingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) {
		return false
	}
	above := r.getBlock(pos.X, pos.Y+1, pos.Z)
	if above != StateNetherrack && above != StateNetherWartBlock {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, StateNetherWartBlock)
	exclusive := r.exclusive && r.boundsReady
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	for i := 0; i < 200; i++ {
		px := pos.X + int(random.NextIntN(6)) - int(random.NextIntN(6))
		py := pos.Y + int(random.NextIntN(2)) - int(random.NextIntN(5))
		pz := pos.Z + int(random.NextIntN(6)) - int(random.NextIntN(6))
		if exclusive && py > minY && py+1 < maxYExcl {
			lx, lz := px&15, pz&15
			if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
				c := r.chunkAt(int32(px>>4), int32(pz>>4))
				if c == nil || !isAirState(c.getBlock(lx, py, lz)) {
					continue
				}
				neighbors := 0
				if nb0 := c.getBlock(lx, py-1, lz); nb0 == StateNetherrack || nb0 == StateNetherWartBlock {
					neighbors++
				}
				if nb1 := c.getBlock(lx, py+1, lz); nb1 == StateNetherrack || nb1 == StateNetherWartBlock {
					neighbors++
				}
				if neighbors <= 1 {
					if nb2 := c.getBlock(lx, py, lz-1); nb2 == StateNetherrack || nb2 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb3 := c.getBlock(lx, py, lz+1); nb3 == StateNetherrack || nb3 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb4 := c.getBlock(lx-1, py, lz); nb4 == StateNetherrack || nb4 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors <= 1 {
					if nb5 := c.getBlock(lx+1, py, lz); nb5 == StateNetherrack || nb5 == StateNetherWartBlock {
						neighbors++
					}
				}
				if neighbors == 1 {
					r.setBlock(px, py, pz, StateNetherWartBlock)
				}
				continue
			}
		}
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		if nb0 := r.getBlock(px, py-1, pz); nb0 == StateNetherrack || nb0 == StateNetherWartBlock {
			neighbors++
		}
		if nb1 := r.getBlock(px, py+1, pz); nb1 == StateNetherrack || nb1 == StateNetherWartBlock {
			neighbors++
		}
		if neighbors <= 1 {
			if nb2 := r.getBlock(px, py, pz-1); nb2 == StateNetherrack || nb2 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb3 := r.getBlock(px, py, pz+1); nb3 == StateNetherrack || nb3 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb4 := r.getBlock(px-1, py, pz); nb4 == StateNetherrack || nb4 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors <= 1 {
			if nb5 := r.getBlock(px+1, py, pz); nb5 == StateNetherrack || nb5 == StateNetherWartBlock {
				neighbors++
			}
		}
		if neighbors == 1 {
			r.setBlock(px, py, pz, StateNetherWartBlock)
		}
	}
	for i := 0; i < 100; i++ {
		px := pos.X + int(random.NextIntN(8)) - int(random.NextIntN(8))
		py := pos.Y + int(random.NextIntN(2)) - int(random.NextIntN(7))
		pz := pos.Z + int(random.NextIntN(8)) - int(random.NextIntN(8))
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		ab := r.getBlock(px, py+1, pz)
		if ab != StateNetherrack && ab != StateNetherWartBlock {
			continue
		}
		length := springMthNextInt(random, 1, 8)
		if random.NextIntN(6) == 0 {
			length *= 2
		}
		if random.NextIntN(5) == 0 {
			length = 1
		}
		r.placeNetherWeepingVinesColumnFast(nb, random, px, py, pz, length, 17, 25)
	}
	return true
}

func (r *decorationRegion) placeNetherWeepingVines(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	return r.placeNetherWeepingVinesFast(loadNetherBlocks(), random, pos)
}

func (r *decorationRegion) twistingVinesInvalid(x, y, z int) bool {
	if !isAirState(r.getBlock(x, y, z)) {
		return true
	}
	below := r.getBlock(x, y-1, z)
	return below != StateNetherrack &&
		below != StateWarpedNylium &&
		below != StateWarpedWartBlock
}

func (r *decorationRegion) placeNetherTwistingVinesFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.TwistingVinesFeatureConfig) bool {
	if r.twistingVinesInvalid(pos.X, pos.Y, pos.Z) {
		return false
	}
	if !r.boundsReady {
		r.initBounds()
	}
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	exclusive := r.exclusive
	total := cfg.SpreadWidth * cfg.SpreadWidth

	for i := 0; i < total; i++ {
		px := pos.X + springMthNextInt(random, -cfg.SpreadWidth, cfg.SpreadWidth)
		py := pos.Y + springMthNextInt(random, -cfg.SpreadHeight, cfg.SpreadHeight)
		pz := pos.Z + springMthNextInt(random, -cfg.SpreadWidth, cfg.SpreadWidth)

		c := r.chunkAt(int32(px>>4), int32(pz>>4))
		lx, lz := px&15, pz&15
		// findFirstAirAboveGround(px, py, pz)
		airY := 0
		foundAir := false
		y := py
		for {
			y--
			if y < minY || y >= maxYExcl {
				break
			}
			var st uint16
			if c != nil {
				if exclusive {
					st = c.getBlock(lx, y, lz)
				} else {
					st = c.GetBlock(lx, y, lz)
				}
			}
			if !isAirState(st) {
				airY = y + 1
				foundAir = true
				break
			}
		}
		if !foundAir {
			continue
		}
		// Inline twistingVinesInvalid(px, airY, pz)
		var atAir, belowAir uint16
		if c != nil {
			if airY >= minY && airY < maxYExcl {
				if exclusive {
					atAir = c.getBlock(lx, airY, lz)
				} else {
					atAir = c.GetBlock(lx, airY, lz)
				}
			}
			if airY-1 >= minY && airY-1 < maxYExcl {
				if exclusive {
					belowAir = c.getBlock(lx, airY-1, lz)
				} else {
					belowAir = c.GetBlock(lx, airY-1, lz)
				}
			}
		}
		if !isAirState(atAir) || (belowAir != StateNetherrack && belowAir != StateWarpedNylium && belowAir != StateWarpedWartBlock) {
			continue
		}
		length := springMthNextInt(random, 1, cfg.MaxHeight)
		if random.NextIntN(6) == 0 {
			length *= 2
		}
		if random.NextIntN(5) == 0 {
			length = 1
		}
		cy := airY
		for step := 1; step <= length; step++ {
			if isAirState(r.getBlock(px, cy, pz)) {
				if step == length || !isAirState(r.getBlock(px, cy+1, pz)) {
					age := min(max(springMthNextInt(random, 17, 25), 0), 25)
					r.setBlock(px, cy, pz, nb.twistingVines[age])
					break
				}
				r.setBlock(px, cy, pz, nb.twistingVinesPlant)
			}
			cy++
		}
	}
	return true
}

func (r *decorationRegion) placeNetherTwistingVines(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.TwistingVinesFeatureConfig) bool {
	return r.placeNetherTwistingVinesFast(loadNetherBlocks(), random, pos, cfg)
}
