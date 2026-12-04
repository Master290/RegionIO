package world

import (
	"fmt"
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
