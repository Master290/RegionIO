package world

import (
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

const undergroundOresStage = 6

type resolvedOreTarget struct {
	state        uint16
	replaceables map[uint16]bool
}

type fastOreTarget struct {
	state       uint16
	singleState uint16
	hasSingle   bool
	table       *[totalBlockStates]bool
}

func (t *fastOreTarget) matches(st uint16) bool {
	if t.hasSingle {
		return st == t.singleState
	}
	return int(st) < totalBlockStates && t.table[st]
}

type oreSphere struct{ x, y, z, radius float64 }

type oreSphereBox struct {
	minX, maxX int
	minY, maxY int
	minZ, maxZ int
}

type oreTargetCacheKey struct {
	set           *worldgen.FeatureSet
	size          int
	targetLen     int
	firstState    string
	firstPredType string
	firstTag      string
	firstBlock    string
	lastState     string
	lastPredType  string
	lastTag       string
	lastBlock     string
}

const (
	maxOreTargetCacheEntries = 512
)

type cachedBlockTag struct {
	names []string
	set   map[string]bool
}

// blockTagIndex precomputes immutable flattened tag sets for a FeatureSet and
// lazily caches flat [totalBlockStates]bool state tables per tag.
type blockTagIndex struct {
	set     *worldgen.FeatureSet
	tags    map[string]cachedBlockTag
	stateMu sync.RWMutex
	states  map[string]*[totalBlockStates]bool
}

type compiledVanillaOreEntry struct {
	featureIndex int
	oreID        int
	size         int
	discard      float64
	plan         worldgen.PlacementPlan
	targets      []fastOreTarget
}

type vanillaOreIndex struct {
	set      *worldgen.FeatureSet
	byBiome  map[string][]compiledVanillaOreEntry
	numWords int
}

var (
	oreTargetCacheMu sync.RWMutex
	oreTargetCache   = make(map[oreTargetCacheKey][]resolvedOreTarget)

	defaultBlockTagIdx atomic.Pointer[blockTagIndex]
	blockTagIdxMu      sync.RWMutex
	blockTagIdxBySet   = make(map[*worldgen.FeatureSet]*blockTagIndex)

	defaultVanillaOreIdx atomic.Pointer[vanillaOreIndex]
	vanillaOreIdxMu      sync.RWMutex
	vanillaOreIdxBySet   = make(map[*worldgen.FeatureSet]*vanillaOreIndex)
)

func getBlockTagIndex(set *worldgen.FeatureSet) *blockTagIndex {
	if set == nil {
		return nil
	}
	if idx := defaultBlockTagIdx.Load(); idx != nil && idx.set == set {
		return idx
	}
	blockTagIdxMu.RLock()
	idx := blockTagIdxBySet[set]
	blockTagIdxMu.RUnlock()
	if idx != nil {
		return idx
	}
	built := buildBlockTagIndex(set)
	blockTagIdxMu.Lock()
	if existing := blockTagIdxBySet[set]; existing != nil {
		blockTagIdxMu.Unlock()
		return existing
	}
	blockTagIdxBySet[set] = built
	if defaultBlockTagIdx.Load() == nil {
		defaultBlockTagIdx.Store(built)
	}
	blockTagIdxMu.Unlock()
	return built
}

func buildBlockTagIndex(set *worldgen.FeatureSet) *blockTagIndex {
	tags := make(map[string]cachedBlockTag, len(set.BlockTags))
	visiting := make(map[string]bool, 8)
	for tag := range set.BlockTags {
		names := flattenBlockTagUncached(set, tag, visiting)
		memberSet := make(map[string]bool, len(names))
		for _, n := range names {
			memberSet[n] = true
		}
		tags[tag] = cachedBlockTag{names: names, set: memberSet}
	}
	return &blockTagIndex{
		set:    set,
		tags:   tags,
		states: make(map[string]*[totalBlockStates]bool, 32),
	}
}

func getBlockTagStateTable(set *worldgen.FeatureSet, tag string) *[totalBlockStates]bool {
	idx := getBlockTagIndex(set)
	if idx == nil {
		return nil
	}
	norm := strings.TrimPrefix(tag, "#")
	idx.stateMu.RLock()
	if tbl, ok := idx.states[norm]; ok {
		idx.stateMu.RUnlock()
		return tbl
	}
	idx.stateMu.RUnlock()

	stateByIDOnce.Do(buildStateTable)
	tbl := new([totalBlockStates]bool)
	bt := idx.tags[norm]
	for name := range bt.set {
		for _, id := range idsByName[name] {
			if int(id) < totalBlockStates {
				tbl[id] = true
			}
		}
	}
	idx.stateMu.Lock()
	if existing, ok := idx.states[norm]; ok {
		idx.stateMu.Unlock()
		return existing
	}
	idx.states[norm] = tbl
	idx.stateMu.Unlock()
	return tbl
}

func getVanillaOreIndex(set *worldgen.FeatureSet) *vanillaOreIndex {
	if set == nil {
		return nil
	}
	if idx := defaultVanillaOreIdx.Load(); idx != nil && idx.set == set {
		return idx
	}
	vanillaOreIdxMu.RLock()
	idx := vanillaOreIdxBySet[set]
	vanillaOreIdxMu.RUnlock()
	if idx != nil {
		return idx
	}
	built := buildVanillaOreIndex(set)
	vanillaOreIdxMu.Lock()
	if existing := vanillaOreIdxBySet[set]; existing != nil {
		vanillaOreIdxMu.Unlock()
		return existing
	}
	vanillaOreIdxBySet[set] = built
	if defaultVanillaOreIdx.Load() == nil {
		defaultVanillaOreIdx.Store(built)
	}
	vanillaOreIdxMu.Unlock()
	return built
}

func buildVanillaOreIndex(set *worldgen.FeatureSet) *vanillaOreIndex {
	type compiledOre struct {
		oreID   int
		size    int
		discard float64
		plan    worldgen.PlacementPlan
		targets []fastOreTarget
		valid   bool
	}
	byName := make(map[string]compiledOre, 64)
	nextID := 0
	byBiome := make(map[string][]compiledVanillaOreEntry, len(set.Biomes))
	for biomeName, biome := range set.Biomes {
		if len(biome.Features) <= undergroundOresStage {
			continue
		}
		var entries []compiledVanillaOreEntry
		for featureIndex, name := range biome.Features[undergroundOresStage] {
			co, ok := byName[name]
			if !ok {
				placed := set.Placed[name]
				configured := set.Configured[placed.Feature]
				if configured.Type == "minecraft:ore" {
					config, err := set.Ore(placed.Feature)
					if err != nil {
						panic(err)
					}
					plan, err := set.Placement(name)
					if err != nil {
						panic(err)
					}
					targets, targetsOK := compileFastOreTargets(set, config)
					if targetsOK {
						co = compiledOre{
							oreID:   nextID,
							size:    config.Size,
							discard: config.DiscardAirExposure,
							plan:    plan,
							targets: targets,
							valid:   true,
						}
						nextID++
					}
				}
				byName[name] = co
			}
			if !co.valid {
				continue
			}
			entries = append(entries, compiledVanillaOreEntry{
				featureIndex: featureIndex,
				oreID:        co.oreID,
				size:         co.size,
				discard:      co.discard,
				plan:         co.plan,
				targets:      co.targets,
			})
		}
		if len(entries) > 0 {
			byBiome[biomeName] = entries
		}
	}
	numWords := (nextID + 63) >> 6
	if numWords < 1 {
		numWords = 1
	}
	return &vanillaOreIndex{
		set:      set,
		byBiome:  byBiome,
		numWords: numWords,
	}
}

func compileFastOreTargets(set *worldgen.FeatureSet, config worldgen.OreFeatureConfig) ([]fastOreTarget, bool) {
	resolved, ok := resolveOreTargets(set, config)
	if !ok {
		return nil, false
	}
	out := make([]fastOreTarget, len(resolved))
	for i, rt := range resolved {
		ft := fastOreTarget{state: rt.state}
		if len(rt.replaceables) == 1 {
			for k := range rt.replaceables {
				ft.singleState = k
				ft.hasSingle = true
			}
		} else {
			tbl := new([totalBlockStates]bool)
			for k, v := range rt.replaceables {
				if v && int(k) < totalBlockStates {
					tbl[k] = true
				}
			}
			ft.table = tbl
		}
		out[i] = ft
	}
	return out, true
}

func chunkOceanFloorMap(c *Chunk) [16][16]int {
	var floor [16][16]int
	c.mu.RLock()
	defer c.mu.RUnlock()
	minY := c.minY()
	startSec, endSec := c.sectionBounds()
	topSec := startSec - 1
	for si := endSec - 1; si >= startSec; si-- {
		if c.sections[si] != nil {
			topSec = si
			break
		}
	}
	if topSec < startSec {
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				floor[lx][lz] = minY
			}
		}
		return floor
	}
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			colOff := (lz << 4) | lx
			found := minY
		secLoop:
			for si := topSec; si >= startSec; si-- {
				sec := c.sections[si]
				if sec == nil {
					continue
				}
				baseY := MinY + (si << 4)
				for ly := 15; ly >= 0; ly-- {
					if stateFlags(sec[(ly<<8)|colOff])&flagBlocksMotion != 0 {
						found = baseY + ly + 1
						break secLoop
					}
				}
			}
			floor[lx][lz] = found
		}
	}
	return floor
}

func placeVanillaOres(c *Chunk, seed int64, cx, cz int32, biomes *[16][16]string) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		panic("world: loading feature datapack: " + err.Error())
	}
	oreIdx := getVanillaOreIndex(set)
	floor := chunkOceanFloorMap(c)
	random, decorationSeed := worldgen.DecorationRandom(seed, int(cx), int(cz))

	// Check if all 16 sampled biome cells share one biome (common case).
	firstBiome := biomes[0][0]
	uniformBiome := true
	for bx := 0; bx < 16 && uniformBiome; bx += 4 {
		for bz := 0; bz < 16; bz += 4 {
			if biomes[bx][bz] != firstBiome {
				uniformBiome = false
				break
			}
		}
	}

	var visitedScratch [256]uint64
	var sphereScratch [64]oreSphere
	var writes uint64

	c.mu.Lock()
	defer func() {
		if writes > 0 {
			c.revision.Add(writes)
			c.lightReady = false
			c.lightValidated = false
		}
		c.mu.Unlock()
	}()

	runEntry := func(entry *compiledVanillaOreEntry) {
		random.SetFeatureSeed(decorationSeed, entry.featureIndex, undergroundOresStage)
		if entry.plan.RarityChance > 0 && random.NextIntN(int32(entry.plan.RarityChance)) != 0 {
			return
		}
		attempts := entry.plan.Count.Sample(random)
		baseX := int(cx) * 16
		baseZ := int(cz) * 16
		for attempt := 0; attempt < attempts; attempt++ {
			x := baseX + int(random.NextIntN(16))
			z := baseZ + int(random.NextIntN(16))
			y := entry.plan.SampleY(random, MinY, WorldHeight)
			writes += placeOreEllipsoidChunkLocked(c, random, x, y, z, entry.size, entry.discard, entry.targets, &floor, &visitedScratch, &sphereScratch)
		}
	}

	if uniformBiome {
		entries := oreIdx.byBiome[firstBiome]
		if oreIdx.numWords <= 4 {
			var seenBits [4]uint64
			for i := range entries {
				id := entries[i].oreID
				w, m := id>>6, uint64(1)<<(uint(id)&63)
				if seenBits[w]&m != 0 {
					continue
				}
				seenBits[w] |= m
				runEntry(&entries[i])
			}
			return
		}
		seenBits := make([]uint64, oreIdx.numWords)
		for i := range entries {
			id := entries[i].oreID
			w, m := id>>6, uint64(1)<<(uint(id)&63)
			if seenBits[w]&m != 0 {
				continue
			}
			seenBits[w] |= m
			runEntry(&entries[i])
		}
		return
	}

	var seenStack [4]uint64
	var seenBits []uint64
	if oreIdx.numWords <= len(seenStack) {
		seenBits = seenStack[:oreIdx.numWords]
	} else {
		seenBits = make([]uint64, oreIdx.numWords)
	}
	for bx := 0; bx < 16; bx += 4 {
		for bz := 0; bz < 16; bz += 4 {
			entries := oreIdx.byBiome[biomes[bx][bz]]
			for i := range entries {
				id := entries[i].oreID
				w, m := id>>6, uint64(1)<<(uint(id)&63)
				if seenBits[w]&m != 0 {
					continue
				}
				seenBits[w] |= m
				runEntry(&entries[i])
			}
		}
	}
}

func resolveOreTargets(set *worldgen.FeatureSet, config worldgen.OreFeatureConfig) ([]resolvedOreTarget, bool) {
	if len(config.Targets) == 0 {
		return nil, false
	}
	t0 := config.Targets[0]
	tLast := config.Targets[len(config.Targets)-1]
	key := oreTargetCacheKey{
		set:           set,
		size:          config.Size,
		targetLen:     len(config.Targets),
		firstState:    t0.State.Name,
		firstPredType: t0.Target.PredicateType,
		firstTag:      t0.Target.Tag,
		firstBlock:    t0.Target.Block,
		lastState:     tLast.State.Name,
		lastPredType:  tLast.Target.PredicateType,
		lastTag:       tLast.Target.Tag,
		lastBlock:     tLast.Target.Block,
	}
	oreTargetCacheMu.RLock()
	if cached, ok := oreTargetCache[key]; ok {
		oreTargetCacheMu.RUnlock()
		return cached, len(cached) > 0
	}
	oreTargetCacheMu.RUnlock()

	targets := make([]resolvedOreTarget, 0, len(config.Targets))
	for _, target := range config.Targets {
		state, ok := nameToStateID(target.State.Name, nil)
		if !ok {
			return nil, false
		}
		var replaceables map[uint16]bool
		switch target.Target.PredicateType {
		case "minecraft:tag_match":
			replaceables = tagStateIDs(set, target.Target.Tag)
		case "minecraft:block_match":
			if target.Target.Block != "" {
				replaceables = blockSetStateIDs(set, []string{target.Target.Block})
			}
		default:
			return nil, false
		}
		if len(replaceables) == 0 {
			return nil, false
		}
		targets = append(targets, resolvedOreTarget{state: state, replaceables: replaceables})
	}
	oreTargetCacheMu.Lock()
	if len(oreTargetCache) >= maxOreTargetCacheEntries {
		clear(oreTargetCache)
	}
	oreTargetCache[key] = targets
	oreTargetCacheMu.Unlock()
	return targets, true
}

func getCachedBlockTag(set *worldgen.FeatureSet, tag string) cachedBlockTag {
	if idx := getBlockTagIndex(set); idx != nil {
		if entry, ok := idx.tags[tag]; ok {
			return entry
		}
		return cachedBlockTag{}
	}
	return cachedBlockTag{}
}

func flattenBlockTag(set *worldgen.FeatureSet, tag string, visiting map[string]bool) []string {
	if visiting == nil {
		return getCachedBlockTag(set, tag).names
	}
	return flattenBlockTagUncached(set, tag, visiting)
}

func flattenBlockTagUncached(set *worldgen.FeatureSet, tag string, visiting map[string]bool) []string {
	if visiting[tag] {
		return nil
	}
	visiting[tag] = true
	defer delete(visiting, tag)
	var names []string
	for _, value := range set.BlockTags[tag] {
		if len(value) > 0 && value[0] == '#' {
			names = append(names, flattenBlockTagUncached(set, value[1:], visiting)...)
		} else {
			names = append(names, value)
		}
	}
	return names
}

func placeOreEllipsoid(c *Chunk, random worldgen.RandomSource, originX, originY, originZ, size int, discard float64, targets []resolvedOreTarget) {
	placeOreEllipsoidWithFloor(c, random, originX, originY, originZ, size, discard, targets, nil)
}

func placeOreEllipsoidWithFloor(c *Chunk, random worldgen.RandomSource, originX, originY, originZ, size int, discard float64, targets []resolvedOreTarget, floor *[16][16]int) {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)
	if !oreVeinPassesHeightGate(originX, originY, originZ, size, func(x, z int) (int, bool) {
		lx, lz := x-int(c.X)*16, z-int(c.Z)*16
		if lx < 0 || lx >= 16 || lz < 0 || lz >= 16 {
			return 0, false
		}
		if floor != nil {
			return floor[lx][lz], true
		}
		for y := MinY + WorldHeight - 1; y >= MinY; y-- {
			if stateFlags(c.GetBlock(lx, y, lz))&flagBlocksMotion != 0 {
				return y + 1, true
			}
		}
		return MinY, true
	}) {
		return
	}
	var sphereBuf [64]oreSphere
	spheres := buildOreSpheresInto(random, setup, sphereBuf[:0])
	walkOreBlocks(spheres, func(x, y, z int) {
		localX := x - int(c.X)*16
		if localX < 0 || localX >= 16 {
			return
		}
		if y < MinY || y >= MinY+WorldHeight {
			return
		}
		localZ := z - int(c.Z)*16
		if localZ < 0 || localZ >= 16 {
			return
		}
		current := c.GetBlock(localX, y, localZ)
		for _, target := range targets {
			if !canPlaceOreBlock(current, target, discard, random, func() bool {
				return exposedToAir(c, localX, y, localZ)
			}) {
				continue
			}
			c.SetBlock(localX, y, localZ, target.state)
			break
		}
	})
}

func exposedToAirChunkLocked(c *Chunk, x, y, z int) bool {
	if x+1 < 16 && isAirState(c.getBlock(x+1, y, z)) {
		return true
	}
	if x-1 >= 0 && isAirState(c.getBlock(x-1, y, z)) {
		return true
	}
	if isAirState(c.getBlock(x, y+1, z)) {
		return true
	}
	if isAirState(c.getBlock(x, y-1, z)) {
		return true
	}
	if z+1 < 16 && isAirState(c.getBlock(x, y, z+1)) {
		return true
	}
	if z-1 >= 0 && isAirState(c.getBlock(x, y, z-1)) {
		return true
	}
	return false
}

func placeOreEllipsoidChunkLocked(
	c *Chunk,
	random worldgen.RandomSource,
	originX, originY, originZ, size int,
	discard float64,
	targets []fastOreTarget,
	floor *[16][16]int,
	visitedScratch *[256]uint64,
	sphereScratch *[64]oreSphere,
) uint64 {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)

	// Height gate against chunk floor map.
	extent := float64(size) / 8.0
	cols := int(math.Ceil(extent))
	span := int(math.Ceil((float64(size)/16.0*2.0 + 1.0) / 2.0))
	gateMinX := originX - cols - span
	gateMinY := originY - 2 - span
	gateMinZ := originZ - cols - span
	gateMaxX := gateMinX + 2*(cols+span)
	gateMaxZ := gateMinZ + 2*(cols+span)
	baseX := int(c.X) * 16
	baseZ := int(c.Z) * 16
	lxLo := gateMinX - baseX
	if lxLo < 0 {
		lxLo = 0
	}
	lxHi := gateMaxX - baseX
	if lxHi > 15 {
		lxHi = 15
	}
	lzLo := gateMinZ - baseZ
	if lzLo < 0 {
		lzLo = 0
	}
	lzHi := gateMaxZ - baseZ
	if lzHi > 15 {
		lzHi = 15
	}
	passed := false
	for lx := lxLo; lx <= lxHi && !passed; lx++ {
		for lz := lzLo; lz <= lzHi; lz++ {
			if gateMinY <= floor[lx][lz] {
				passed = true
				break
			}
		}
	}
	if !passed {
		return 0
	}

	spheres := buildOreSpheresInto(random, setup, sphereScratch[:0])

	var boxesBuf [64]oreSphereBox
	var boxes []oreSphereBox
	if len(spheres) <= len(boxesBuf) {
		boxes = boxesBuf[:len(spheres)]
	} else {
		boxes = make([]oreSphereBox, len(spheres))
	}
	boxMinX, boxMaxX := math.MaxInt, math.MinInt
	boxMinY, boxMaxY := math.MaxInt, math.MinInt
	boxMinZ, boxMaxZ := math.MaxInt, math.MinInt
	hasValid := false
	for i, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		hasValid = true
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		boxes[i] = oreSphereBox{minX, maxX, minY, maxY, minZ, maxZ}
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
		return 0
	}
	// Quick reject if entire vein bounding box is outside chunk X/Z or world Y.
	if boxMaxX < baseX || boxMinX >= baseX+16 || boxMaxZ < baseZ || boxMinZ >= baseZ+16 ||
		boxMaxY < MinY || boxMinY >= MinY+WorldHeight {
		return 0
	}

	var writes uint64
	placeAt := func(x, y, z int) {
		localX := x - baseX
		if localX < 0 || localX >= 16 {
			return
		}
		if y < MinY || y >= MinY+WorldHeight {
			return
		}
		localZ := z - baseZ
		if localZ < 0 || localZ >= 16 {
			return
		}
		si := (y - MinY) >> 4
		sec := c.sections[si]
		var current uint16
		if sec != nil {
			current = sec[(y&15)<<8|(localZ<<4)|localX]
		}
		for i := range targets {
			t := &targets[i]
			if !t.matches(current) {
				continue
			}
			if discard > 0 {
				if discard >= 1.0 || random.NextFloat() < float32(discard) {
					if exposedToAirChunkLocked(c, localX, y, localZ) {
						continue
					}
				}
			}
			if sec == nil {
				sec = c.section(si)
			}
			idx := (y&15)<<8 | (localZ << 4) | localX
			if sec[idx] != t.state {
				sec[idx] = t.state
				writes++
			}
			break
		}
	}

	spanX := boxMaxX - boxMinX + 1
	spanY := boxMaxY - boxMinY + 1
	spanZ := boxMaxZ - boxMinZ + 1
	totalCells := spanX * spanY * spanZ
	if totalCells > 0 && totalCells <= len(visitedScratch)*64 {
		words := (totalCells + 63) >> 6
		clear(visitedScratch[:words])
		for i, sphere := range spheres {
			rad := sphere.radius
			if rad < 0 {
				continue
			}
			b := boxes[i]
			xLo := b.minX
			if xLo < baseX {
				xLo = baseX
			}
			xHi := b.maxX
			if xHi > baseX+15 {
				xHi = baseX + 15
			}
			if xLo > xHi {
				continue
			}
			yMin := b.minY
			if yMin < MinY {
				yMin = MinY
			}
			yMax := b.maxY
			if yMax >= MinY+WorldHeight {
				yMax = MinY + WorldHeight - 1
			}
			if yMin > yMax {
				continue
			}
			zMin := b.minZ
			if zMin < baseZ {
				zMin = baseZ
			}
			zMax := b.maxZ
			if zMax > baseZ+15 {
				zMax = baseZ + 15
			}
			if zMin > zMax {
				continue
			}
			sx, sy, sz := sphere.x, sphere.y, sphere.z
			useSqrtY := yMax-yMin > 4
			useSqrtZ := zMax-zMin > 4
			for x := xLo; x <= xHi; x++ {
				dx := (float64(x) + 0.5 - sx) / rad
				dx2 := dx * dx
				if dx2 >= 1 {
					continue
				}
				xBase := (x - boxMinX) * spanY
				yLo, yHi := yMin, yMax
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
					zLo, zHi := zMin, zMax
					safeZLo, safeZHi := zMax+1, zMin-1
					if useSqrtZ {
						halfZ := math.Sqrt(1.0-dxy2) * rad
						if lo := int(math.Floor(sz-halfZ-0.5)) - 1; lo > zLo {
							zLo = lo
						}
						if hi := int(math.Ceil(sz+halfZ-0.5)) + 1; hi < zHi {
							zHi = hi
						}
						if halfZ >= 2.0 {
							sLo := int(math.Ceil(sz-halfZ-0.5)) + 1
							sHi := int(math.Floor(sz+halfZ-0.5)) - 1
							if sLo <= sHi {
								safeZLo, safeZHi = sLo, sHi
							}
						}
					}
					for z := zLo; z <= zHi; z++ {
						idx := xyBase + (z - boxMinZ)
						word, mask := idx>>6, uint64(1)<<(uint(idx)&63)
						if visitedScratch[word]&mask != 0 {
							continue
						}
						if z < safeZLo || z > safeZHi {
							dz := (float64(z) + 0.5 - sz) / rad
							if dxy2+dz*dz >= 1 {
								continue
							}
						}
						visitedScratch[word] |= mask
						placeAt(x, y, z)
					}
				}
			}
		}
		return writes
	}

	walkOreBlocks(spheres, placeAt)
	return writes
}

// placeFastOreEllipsoidRegion places an ore vein into a decorationRegion using
// precompiled flat target tables and caller-owned scratch buffers.
func placeFastOreEllipsoidRegion(
	region *decorationRegion,
	random worldgen.RandomSource,
	originX, originY, originZ, size int,
	discard float64,
	targets []fastOreTarget,
	visitedScratch *[256]uint64,
	sphereScratch *[64]oreSphere,
) {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)
	// Fast OCEAN_FLOOR_WG height gate.
	extent := float64(size) / 8.0
	cols := int(math.Ceil(extent))
	span := int(math.Ceil((float64(size)/16.0*2.0 + 1.0) / 2.0))
	gateMinX := originX - cols - span
	gateMinY := originY - 2 - span
	gateMinZ := originZ - cols - span
	gateMaxX := gateMinX + 2*(cols+span)
	gateMaxZ := gateMinZ + 2*(cols+span)
	passed := false
	rMinY := region.minY()
	for x := gateMinX; x <= gateMaxX && !passed; x++ {
		cx := int32(x >> 4)
		lx := x & 15
		var lastCZ int32 = math.MinInt32
		var lastTop *worldgenTopY
		for z := gateMinZ; z <= gateMaxZ; z++ {
			cz := int32(z >> 4)
			if cz != lastCZ {
				lastCZ = cz
				lastTop = region.topYAt(cx, cz)
			}
			h := rMinY
			if lastTop != nil {
				h = int(lastTop.floor[(z&15)*16+lx])
			}
			if gateMinY <= h {
				passed = true
				break
			}
		}
	}
	if !passed {
		return
	}

	spheres := buildOreSpheresInto(random, setup, sphereScratch[:0])
	var boxesBuf [64]oreSphereBox
	var boxes []oreSphereBox
	if len(spheres) <= len(boxesBuf) {
		boxes = boxesBuf[:len(spheres)]
	} else {
		boxes = make([]oreSphereBox, len(spheres))
	}
	boxMinX, boxMaxX := math.MaxInt, math.MinInt
	boxMinY, boxMaxY := math.MaxInt, math.MinInt
	boxMinZ, boxMaxZ := math.MaxInt, math.MinInt
	hasValid := false
	for i, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		hasValid = true
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		boxes[i] = oreSphereBox{minX, maxX, minY, maxY, minZ, maxZ}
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
	rMaxYExcl := rMinY + region.worldHeight()

	placeBlock := func(x, y, z int) {
		if y < rMinY || y >= rMaxYExcl {
			return
		}
		current := region.getBlock(x, y, z)
		for i := range targets {
			t := &targets[i]
			if !t.matches(current) {
				continue
			}
			if discard > 0 {
				if discard >= 1.0 || random.NextFloat() < float32(discard) {
					if isAirState(region.getBlock(x+1, y, z)) ||
						isAirState(region.getBlock(x-1, y, z)) ||
						isAirState(region.getBlock(x, y+1, z)) ||
						isAirState(region.getBlock(x, y-1, z)) ||
						isAirState(region.getBlock(x, y, z+1)) ||
						isAirState(region.getBlock(x, y, z-1)) {
						continue
					}
				}
			}
			region.setBlock(x, y, z, t.state)
			break
		}
	}

	spanX := boxMaxX - boxMinX + 1
	spanY := boxMaxY - boxMinY + 1
	spanZ := boxMaxZ - boxMinZ + 1
	totalCells := spanX * spanY * spanZ
	if totalCells > 0 && totalCells <= len(visitedScratch)*64 {
		words := (totalCells + 63) >> 6
		clear(visitedScratch[:words])
		for i, sphere := range spheres {
			rad := sphere.radius
			if rad < 0 {
				continue
			}
			b := boxes[i]
			yMin := b.minY
			if yMin < rMinY {
				yMin = rMinY
			}
			yMax := b.maxY
			if yMax >= rMaxYExcl {
				yMax = rMaxYExcl - 1
			}
			if yMin > yMax {
				continue
			}
			sx, sy, sz := sphere.x, sphere.y, sphere.z
			useSqrtY := yMax-yMin > 4
			useSqrtZ := b.maxZ-b.minZ > 4
			for x := b.minX; x <= b.maxX; x++ {
				dx := (float64(x) + 0.5 - sx) / rad
				dx2 := dx * dx
				if dx2 >= 1 {
					continue
				}
				xBase := (x - boxMinX) * spanY
				yLo, yHi := yMin, yMax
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
					zLo, zHi := b.minZ, b.maxZ
					safeZLo, safeZHi := b.maxZ+1, b.minZ-1
					if useSqrtZ {
						halfZ := math.Sqrt(1.0-dxy2) * rad
						if lo := int(math.Floor(sz-halfZ-0.5)) - 1; lo > zLo {
							zLo = lo
						}
						if hi := int(math.Ceil(sz+halfZ-0.5)) + 1; hi < zHi {
							zHi = hi
						}
						if halfZ >= 2.0 {
							sLo := int(math.Ceil(sz-halfZ-0.5)) + 1
							sHi := int(math.Floor(sz+halfZ-0.5)) - 1
							if sLo <= sHi {
								safeZLo, safeZHi = sLo, sHi
							}
						}
					}
					for z := zLo; z <= zHi; z++ {
						idx := xyBase + (z - boxMinZ)
						word, mask := idx>>6, uint64(1)<<(uint(idx)&63)
						if visitedScratch[word]&mask != 0 {
							continue
						}
						if z < safeZLo || z > safeZHi {
							dz := (float64(z) + 0.5 - sz) / rad
							if dxy2+dz*dz >= 1 {
								continue
							}
						}
						visitedScratch[word] |= mask
						placeBlock(x, y, z)
					}
				}
			}
		}
		return
	}

	walkOreBlocks(spheres, placeBlock)
}

// oreVeinSetup carries OreFeature.place's drawn axis parameters between the
// setup draws and the sphere chain, so the height gate can sit between them.
type oreVeinSetup struct {
	x0, x1, z0, z1, y0, y1 float64
	size                   int
}

// drawOreVeinSetup consumes OreFeature.place's three setup draws: the vein
// angle (nextFloat) and the two vertical anchors (nextInt(3) each).
func drawOreVeinSetup(random worldgen.RandomSource, originX, originY, originZ, size int) oreVeinSetup {
	angle := random.NextFloat() * float32(math.Pi)
	extent := float32(size) / 8.0
	// OreFeature.place uses java.lang.Math for the vein axis. The later radius
	// wave uses Mth.sin, but using the lookup table here shifts every sphere.
	xOffset := math.Sin(float64(angle)) * float64(extent)
	zOffset := math.Cos(float64(angle)) * float64(extent)
	return oreVeinSetup{
		x0:   float64(originX) + xOffset,
		x1:   float64(originX) - xOffset,
		z0:   float64(originZ) + zOffset,
		z1:   float64(originZ) - zOffset,
		y0:   float64(originY + int(random.NextIntN(3)) - 2),
		y1:   float64(originY + int(random.NextIntN(3)) - 2),
		size: size,
	}
}

// oreVeinPassesHeightGate mirrors OreFeature.place's search-box scan: the vein
// runs only when at least one column of the box reaches down to (or below)
// the ocean-floor heightmap, evaluated live at feature time. Rejected veins
// consume no sphere draws, which keeps later placement positions aligned.
func oreVeinPassesHeightGate(originX, originY, originZ, size int, heightAt func(x, z int) (int, bool)) bool {
	extent := float64(size) / 8.0
	cols := int(math.Ceil(extent))
	span := int(math.Ceil((float64(size)/16.0*2.0 + 1.0) / 2.0))
	minX := originX - cols - span
	minY := originY - 2 - span
	minZ := originZ - cols - span
	maxX := minX + 2*(cols+span)
	maxZ := minZ + 2*(cols+span)
	for x := minX; x <= maxX; x++ {
		for z := minZ; z <= maxZ; z++ {
			height, ok := heightAt(x, z)
			if ok && minY <= height {
				return true
			}
		}
	}
	return false
}

func buildOreSpheres(random worldgen.RandomSource, originX, originY, originZ, size int) []oreSphere {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)
	return buildOreSpheresFrom(random, setup)
}

func buildOreSpheresFrom(random worldgen.RandomSource, setup oreVeinSetup) []oreSphere {
	return buildOreSpheresInto(random, setup, make([]oreSphere, 0, setup.size))
}

func buildOreSpheresInto(random worldgen.RandomSource, setup oreVeinSetup, dst []oreSphere) []oreSphere {
	size := setup.size
	x0, x1 := setup.x0, setup.x1
	z0, z1 := setup.z0, setup.z1
	y0, y1 := setup.y0, setup.y1
	dxSeg := x1 - x0
	dySeg := y1 - y0
	dzSeg := z1 - z0
	fSize32 := float32(size)
	sizeOver16 := float64(size) / 16.0

	var spheres []oreSphere
	if cap(dst) >= size {
		spheres = dst[:size]
	} else {
		spheres = make([]oreSphere, size)
	}
	for i := 0; i < size; i++ {
		t := float32(i) / fSize32
		randomScale := random.NextDouble() * sizeOver16
		wave := worldgen.MthSin(float64(float32(math.Pi)*t)) + float32(1.0)
		radius := (float64(wave)*randomScale + 1.0) / 2.0
		ft := float64(t)
		spheres[i] = oreSphere{
			x:      x0 + dxSeg*ft,
			y:      y0 + dySeg*ft,
			z:      z0 + dzSeg*ft,
			radius: radius,
		}
	}
	n := len(spheres)
	for i := 0; i < n; i++ {
		sir := spheres[i].radius
		if sir < 0 {
			continue
		}
		six, siy, siz := spheres[i].x, spheres[i].y, spheres[i].z
		for j := i + 1; j < n; j++ {
			sjr := spheres[j].radius
			if sjr < 0 {
				continue
			}
			dx, dy, dz := six-spheres[j].x, siy-spheres[j].y, siz-spheres[j].z
			dr := sir - sjr
			if dr*dr > dx*dx+dy*dy+dz*dz {
				if dr > 0 {
					spheres[j].radius = -1
				} else {
					spheres[i].radius = -1
					break
				}
			}
		}
	}
	return spheres
}

func walkOreBlocks(spheres []oreSphere, visit func(x, y, z int)) {
	const maxBitsetWords = 256
	var boxesBuf [64]oreSphereBox
	var boxes []oreSphereBox
	if len(spheres) <= len(boxesBuf) {
		boxes = boxesBuf[:len(spheres)]
	} else {
		boxes = make([]oreSphereBox, len(spheres))
	}
	boxMinX, boxMaxX := math.MaxInt, math.MinInt
	boxMinY, boxMaxY := math.MaxInt, math.MinInt
	boxMinZ, boxMaxZ := math.MaxInt, math.MinInt
	hasValid := false
	for i, sphere := range spheres {
		rad := sphere.radius
		if rad < 0 {
			continue
		}
		hasValid = true
		minX, maxX := int(math.Floor(sphere.x-rad)), int(math.Floor(sphere.x+rad))
		minY, maxY := int(math.Floor(sphere.y-rad)), int(math.Floor(sphere.y+rad))
		minZ, maxZ := int(math.Floor(sphere.z-rad)), int(math.Floor(sphere.z+rad))
		boxes[i] = oreSphereBox{minX, maxX, minY, maxY, minZ, maxZ}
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
	spanX := boxMaxX - boxMinX + 1
	spanY := boxMaxY - boxMinY + 1
	spanZ := boxMaxZ - boxMinZ + 1
	totalCells := spanX * spanY * spanZ

	if totalCells > 0 && totalCells <= 64 {
		var visited uint64
		for i, sphere := range spheres {
			rad := sphere.radius
			if rad < 0 {
				continue
			}
			b := boxes[i]
			sx, sy, sz := sphere.x, sphere.y, sphere.z
			for x := b.minX; x <= b.maxX; x++ {
				dx := (float64(x) + 0.5 - sx) / rad
				dx2 := dx * dx
				if dx2 >= 1 {
					continue
				}
				xBase := (x - boxMinX) * spanY
				for y := b.minY; y <= b.maxY; y++ {
					dy := (float64(y) + 0.5 - sy) / rad
					dxy2 := dx2 + dy*dy
					if dxy2 >= 1 {
						continue
					}
					xyBase := (xBase + (y - boxMinY)) * spanZ
					for z := b.minZ; z <= b.maxZ; z++ {
						mask := uint64(1) << uint(xyBase+(z-boxMinZ))
						if visited&mask != 0 {
							continue
						}
						dz := (float64(z) + 0.5 - sz) / rad
						if dxy2+dz*dz >= 1 {
							continue
						}
						visited |= mask
						visit(x, y, z)
					}
				}
			}
		}
		return
	}

	if totalCells > 0 && totalCells <= 512 {
		var small8 [8]uint64
		walkOreBlocksWithBitset(spheres, boxes, boxMinX, boxMinY, boxMinZ, spanY, spanZ, small8[:], visit)
		return
	}
	if totalCells > 0 && totalCells <= 2048 {
		var med32 [32]uint64
		walkOreBlocksWithBitset(spheres, boxes, boxMinX, boxMinY, boxMinZ, spanY, spanZ, med32[:], visit)
		return
	}
	if totalCells > 0 && totalCells <= maxBitsetWords*64 {
		var big256 [maxBitsetWords]uint64
		walkOreBlocksWithBitset(spheres, boxes, boxMinX, boxMinY, boxMinZ, spanY, spanZ, big256[:], visit)
		return
	}

	visited := make(map[[3]int]bool)
	for i, sphere := range spheres {
		rad := sphere.radius
		if rad < 0 {
			continue
		}
		b := boxes[i]
		sx, sy, sz := sphere.x, sphere.y, sphere.z
		for x := b.minX; x <= b.maxX; x++ {
			dx := (float64(x) + 0.5 - sx) / rad
			dx2 := dx * dx
			if dx2 >= 1 {
				continue
			}
			for y := b.minY; y <= b.maxY; y++ {
				dy := (float64(y) + 0.5 - sy) / rad
				dxy2 := dx2 + dy*dy
				if dxy2 >= 1 {
					continue
				}
				for z := b.minZ; z <= b.maxZ; z++ {
					dz := (float64(z) + 0.5 - sz) / rad
					if dxy2+dz*dz >= 1 {
						continue
					}
					position := [3]int{x, y, z}
					if visited[position] {
						continue
					}
					visited[position] = true
					visit(x, y, z)
				}
			}
		}
	}
}

func walkOreBlocksWithBitset(spheres []oreSphere, boxes []oreSphereBox, boxMinX, boxMinY, boxMinZ, spanY, spanZ int, visited []uint64, visit func(x, y, z int)) {
	for i, sphere := range spheres {
		rad := sphere.radius
		if rad < 0 {
			continue
		}
		b := boxes[i]
		sx, sy, sz := sphere.x, sphere.y, sphere.z
		useSqrtY := b.maxY-b.minY > 4
		useSqrtZ := b.maxZ-b.minZ > 4
		for x := b.minX; x <= b.maxX; x++ {
			dx := (float64(x) + 0.5 - sx) / rad
			dx2 := dx * dx
			if dx2 >= 1 {
				continue
			}
			xBase := (x - boxMinX) * spanY
			yLo, yHi := b.minY, b.maxY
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
				zLo, zHi := b.minZ, b.maxZ
				safeZLo, safeZHi := b.maxZ+1, b.minZ-1
				if useSqrtZ {
					halfZ := math.Sqrt(1.0-dxy2) * rad
					if lo := int(math.Floor(sz-halfZ-0.5)) - 1; lo > zLo {
						zLo = lo
					}
					if hi := int(math.Ceil(sz+halfZ-0.5)) + 1; hi < zHi {
						zHi = hi
					}
					if halfZ >= 2.0 {
						sLo := int(math.Ceil(sz-halfZ-0.5)) + 1
						sHi := int(math.Floor(sz+halfZ-0.5)) - 1
						if sLo <= sHi {
							safeZLo, safeZHi = sLo, sHi
						}
					}
				}
				for z := zLo; z <= zHi; z++ {
					idx := xyBase + (z - boxMinZ)
					word, mask := idx>>6, uint64(1)<<(uint(idx)&63)
					if visited[word]&mask != 0 {
						continue
					}
					if z < safeZLo || z > safeZHi {
						dz := (float64(z) + 0.5 - sz) / rad
						if dxy2+dz*dz >= 1 {
							continue
						}
					}
					visited[word] |= mask
					visit(x, y, z)
				}
			}
		}
	}
}

func exposedToAir(c *Chunk, x, y, z int) bool {
	for _, offset := range [6][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}} {
		nx, ny, nz := x+offset[0], y+offset[1], z+offset[2]
		if nx < 0 || nx >= 16 || nz < 0 || nz >= 16 {
			continue
		}
		if isAirState(c.GetBlock(nx, ny, nz)) {
			return true
		}
	}
	return false
}
