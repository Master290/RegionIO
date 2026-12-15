package world

import (
	"fmt"
	"sort"
	"sync"

	"regionio/internal/worldgen"
)

// NewVanillaLiveGenerators returns a vanilla-faithful single-pass Overworld
// generator pair for live servers.
//
// Unlike NewVanillaRegionGenerators (which replays an independent 5x5 region
// per target chunk for capture-fitted parity benchmarks and therefore can
// disagree across adjacent chunk boundaries when a radius-2 feature alters a
// border tree), NewVanillaLiveGenerators mirrors Minecraft Java 26.1.2's
// persistent chunk-status pipeline:
//   - Base terrain (CARVERS) and frozen WORLDGEN heightmaps are built once per
//     chunk (in parallel across missing chunks).
//   - Each chunk's structure pieces and FEATURES pass execute AT MOST ONCE into
//     persistent shared proto-chunks covering its 3x3 write halo.
//   - A chunk is promoted to FULL once all 9 source chunks in its 3x3
//     neighborhood have completed FEATURES, post-processed, and returned as an
//     isolated snapshot so live mutations never race with neighbor generation.
//
// Because every source chunk places its trees, ores, lakes, and structures
// exactly once into the shared proto-chunks of itself and its 8 neighbors,
// cross-chunk trees and canopies cannot be sheared or orphaned at chunk borders.
func NewVanillaLiveGenerators(seed int64) (Generator, BatchGenerator) {
	gen, filtered := NewVanillaLiveGeneratorsWithOptions(seed, GeneratorOptions{})
	batchGen := BatchGenerator(func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		return filtered(targetX, targetZ, nil)
	})
	return gen, batchGen
}

// NewVanillaLiveGeneratorsWithOptions returns the vanilla-faithful single-pass
// Overworld single-chunk and filtered batch generators configured with
// per-instance options (no global registry or shared worker configuration).
func NewVanillaLiveGeneratorsWithOptions(seed int64, opts GeneratorOptions) (Generator, FilteredBatchGenerator) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	g := newLiveWorldGenerator(seed, od, fluidPicker, veins, carver, newGenWorkerPool(opts.Workers))
	gen := Generator(func(cx, cz int32) *Chunk {
		ch, err := g.generateOne(cx, cz)
		if err != nil {
			panic("world: live generation: " + err.Error())
		}
		return ch
	})
	runFiltered := FilteredBatchGenerator(func(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
		return g.generateBatch(targetX, targetZ, include)
	})
	return gen, runFiltered
}

// NewVanillaLiveGenerator returns the single-chunk vanilla-faithful live
// Overworld generator.
func NewVanillaLiveGenerator(seed int64) Generator {
	gen, _ := NewVanillaLiveGenerators(seed)
	return gen
}

type liveProtoChunk struct {
	chunk        *Chunk
	topY         *worldgenTopY
	postProcess  [][3]int
	postProcSeen map[[3]int]struct{}
}

func (p *liveProtoChunk) recordPostProcess(pos [3]int) {
	if p.postProcSeen == nil {
		p.postProcSeen = make(map[[3]int]struct{}, 16)
	}
	if _, exists := p.postProcSeen[pos]; exists {
		return
	}
	p.postProcSeen[pos] = struct{}{}
	p.postProcess = append(p.postProcess, pos)
}

type liveChunkStructureStarts struct {
	ancientCity   *JigsawStart
	mineshaft     *MineshaftStart
	trailRuins    *JigsawStart
	trialChambers *JigsawStart
	desertPyramid *DesertPyramidStart
	igloo         *IglooStart
	jungleTemple  *JungleTempleStart
	swampHut      *SwampHutStart
	mansion       *WoodlandMansionStart
	monument      *OceanMonumentStart
	outpost       *JigsawStart
	shipwreck     *ShipwreckStart
	village       *JigsawStart
	stronghold    *StrongholdStart
}

type liveWorldGenerator struct {
	seed        int64
	od          *worldgen.OverworldDensity
	fluidPicker worldgen.FluidPicker
	veins       *worldgen.OreVeinifier
	carver      *worldgen.Carver
	terrain     *vanillaTerrainCache

	decMu         sync.Mutex
	proto         map[[2]int32]*liveProtoChunk
	structDone    map[[2]int32]bool
	structStarts  map[[2]int32]*liveChunkStructureStarts
	decorated     map[[2]int32]bool
	finalized     map[[2]int32]bool
	portalsPlaced map[[2]int32]bool
	oceanRuins    map[[2]int32]*pendingOceanRuinBatch
	oceanRuinScan map[[2]int32]bool
}

func newLiveWorldGenerator(
	seed int64,
	od *worldgen.OverworldDensity,
	fluidPicker worldgen.FluidPicker,
	veins *worldgen.OreVeinifier,
	carver *worldgen.Carver,
	pool *genWorkerPool,
) *liveWorldGenerator {
	return &liveWorldGenerator{
		seed:          seed,
		od:            od,
		fluidPicker:   fluidPicker,
		veins:         veins,
		carver:        carver,
		terrain:       newVanillaTerrainCacheWithPool(1024, pool),
		proto:         make(map[[2]int32]*liveProtoChunk, 256),
		structDone:    make(map[[2]int32]bool, 256),
		structStarts:  make(map[[2]int32]*liveChunkStructureStarts, 1024),
		decorated:     make(map[[2]int32]bool, 256),
		finalized:     make(map[[2]int32]bool, 256),
		portalsPlaced: make(map[[2]int32]bool, 32),
		oceanRuins:    make(map[[2]int32]*pendingOceanRuinBatch, 32),
		oceanRuinScan: make(map[[2]int32]bool, 256),
	}
}

func (g *liveWorldGenerator) getStructureStartsLocked(sets *worldgen.StructureSets, sx, sz int32) (*liveChunkStructureStarts, error) {
	key := [2]int32{sx, sz}
	if st, ok := g.structStarts[key]; ok {
		return st, nil
	}
	var st liveChunkStructureStarts
	var any bool
	var err error
	if st.ancientCity, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:ancient_cities", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.ancientCity != nil {
		any = true
	}
	if st.mineshaft, err = MineshaftGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.mineshaft != nil {
		any = true
	}
	if st.trailRuins, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:trail_ruins", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.trailRuins != nil {
		any = true
	}
	if st.trialChambers, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:trial_chambers", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.trialChambers != nil {
		any = true
	}
	if st.desertPyramid, err = DesertPyramidGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.desertPyramid != nil {
		any = true
	}
	if st.igloo, err = IglooGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.igloo != nil {
		any = true
	}
	if st.jungleTemple, err = JungleTempleGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.jungleTemple != nil {
		any = true
	}
	if st.swampHut, err = SwampHutGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.swampHut != nil {
		any = true
	}
	if st.mansion, err = WoodlandMansionGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.mansion != nil {
		any = true
	}
	if st.monument, err = OceanMonumentGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.monument != nil {
		any = true
	}
	if st.outpost, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:pillager_outposts", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.outpost != nil {
		any = true
	}
	if st.shipwreck, err = ShipwreckGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.shipwreck != nil {
		any = true
	}
	if st.village, err = VillageGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.village != nil {
		any = true
	}
	if st.stronghold, err = StrongholdGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.stronghold != nil {
		any = true
	}
	if !any {
		g.structStarts[key] = nil
		return nil, nil
	}
	g.structStarts[key] = &st
	return &st, nil
}

func (g *liveWorldGenerator) warmTerrainKeys(keys [][2]int32) {
	if len(keys) == 0 {
		return
	}
	g.terrain.getEntriesParallel(keys, func(cx, cz int32) *Chunk {
		return generateVanillaWithoutDecoration(g.od, g.fluidPicker, g.veins, g.carver, g.seed, cx, cz)
	})
}

func (g *liveWorldGenerator) generateOne(targetX, targetZ int32) (*Chunk, error) {
	// Pre-build the 5x5 base terrain halo in parallel outside decMu so heavy
	// density/noise/carver stages scale across all CPU cores.
	keys := make([][2]int32, 0, 25)
	for cx := targetX - 2; cx <= targetX+2; cx++ {
		for cz := targetZ - 2; cz <= targetZ+2; cz++ {
			keys = append(keys, [2]int32{cx, cz})
		}
	}
	g.warmTerrainKeys(keys)

	g.decMu.Lock()
	defer g.decMu.Unlock()
	return g.finalizeTargetLocked(targetX, targetZ)
}

func (g *liveWorldGenerator) generateBatch(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
	targets := make([][2]int32, 0, 9)
	seenBase := make(map[[2]int32]bool, 49)
	baseKeys := make([][2]int32, 0, 49)
	for cx := targetX - 1; cx <= targetX+1; cx++ {
		for cz := targetZ - 1; cz <= targetZ+1; cz++ {
			if (cx != targetX || cz != targetZ) && include != nil && !include(cx, cz) {
				continue
			}
			targets = append(targets, [2]int32{cx, cz})
			for bx := cx - 2; bx <= cx+2; bx++ {
				for bz := cz - 2; bz <= cz+2; bz++ {
					k := [2]int32{bx, bz}
					if !seenBase[k] {
						seenBase[k] = true
						baseKeys = append(baseKeys, k)
					}
				}
			}
		}
	}
	g.warmTerrainKeys(baseKeys)

	g.decMu.Lock()
	defer g.decMu.Unlock()
	batch := make(map[[2]int32]*Chunk, len(targets))
	for _, t := range targets {
		ch, err := g.finalizeTargetLocked(t[0], t[1])
		if err != nil {
			return nil, err
		}
		batch[t] = ch
	}
	return batch, nil
}

func (g *liveWorldGenerator) ensureProtoLocked(cx, cz int32) *liveProtoChunk {
	key := [2]int32{cx, cz}
	if p := g.proto[key]; p != nil {
		return p
	}
	entry := g.terrain.getEntry(key, func() *Chunk {
		return generateVanillaWithoutDecoration(g.od, g.fluidPicker, g.veins, g.carver, g.seed, cx, cz)
	})
	clone, _ := entry.chunk.snapshot()
	p := &liveProtoChunk{
		chunk: clone,
		topY:  entry.topY,
	}
	g.proto[key] = p
	return p
}

func (g *liveWorldGenerator) buildRegionLocked(centerX, centerZ, radius int32) (*decorationRegion, error) {
	span := int(2*radius + 1)
	chunks := make([]*Chunk, 0, span*span)
	topYs := make(map[[2]int32]*worldgenTopY, span*span)
	for cx := centerX - radius; cx <= centerX+radius; cx++ {
		for cz := centerZ - radius; cz <= centerZ+radius; cz++ {
			p := g.ensureProtoLocked(cx, cz)
			chunks = append(chunks, p.chunk)
			topYs[[2]int32{cx, cz}] = p.topY
		}
	}
	r, err := newDecorationRegionWithTopY(chunks, topYs)
	if err != nil {
		return nil, err
	}
	r.bindSeed(g.seed)
	return r, nil
}

func (g *liveWorldGenerator) harvestPostProcessLocked(r *decorationRegion) {
	if r == nil || len(r.postProcessPositions) == 0 {
		if r != nil && r.ppScratch != nil {
			r.ppScratch.resetAndRelease()
			r.ppScratch = nil
		}
		return
	}
	for _, pos := range r.postProcessPositions {
		key := [2]int32{int32(pos[0] >> 4), int32(pos[2] >> 4)}
		if p := g.proto[key]; p != nil {
			p.recordPostProcess(pos)
		}
	}
	if r.ppScratch != nil {
		r.ppScratch.positions = r.postProcessPositions[:0]
		r.ppScratch.resetAndRelease()
		r.ppScratch = nil
		r.postProcessPositions = nil
		r.postProcessSeen = nil
	}
}

// ensureChunkStructuresLocked places every structure piece clipped to (cx, cz)
// exactly once before any FEATURES pass reads or writes (cx, cz).
func (g *liveWorldGenerator) ensureChunkStructuresLocked(cx, cz int32) error {
	key := [2]int32{cx, cz}
	if g.structDone[key] {
		return nil
	}
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return err
	}
	r, err := g.buildRegionLocked(cx, cz, 1)
	if err != nil {
		return err
	}
	defer g.harvestPostProcessLocked(r)

	// Step 3 (underground_structures): buried_treasure, mineshafts, trail_ruins,
	// trial_chambers. Ancient cities are placed right after ores inside
	// ensureDecoratedLocked (matching vanilla's deferred ancient city timing).
	if BuriedTreasureGenerationPoint(g.od, sets, g.seed, cx, cz) {
		PlaceBuriedTreasureInChunk(r, g.seed, cx, cz)
	}
	var (
		mineshafts     []*MineshaftStart
		trailRuins     []*JigsawStart
		trialChambers  []*JigsawStart
		desertPyramids []*DesertPyramidStart
		igloos         []*IglooStart
		jungleTemples  []*JungleTempleStart
		swampHuts      []*SwampHutStart
		mansions       []*WoodlandMansionStart
		monuments      []*OceanMonumentStart
		outposts       []*JigsawStart
		shipwrecks     []*ShipwreckStart
		villages       []*JigsawStart
		strongholds    []*StrongholdStart
	)
	for sx := cx - 10; sx <= cx+10; sx++ {
		dx := sx - cx
		if dx < 0 {
			dx = -dx
		}
		for sz := cz - 10; sz <= cz+10; sz++ {
			dz := sz - cz
			if dz < 0 {
				dz = -dz
			}
			dist := dx
			if dz > dist {
				dist = dz
			}
			st, err := g.getStructureStartsLocked(sets, sx, sz)
			if err != nil {
				return err
			}
			if st == nil {
				continue
			}
			if dist <= 10 && st.trialChambers != nil {
				trialChambers = append(trialChambers, st.trialChambers)
			}
			if dist <= 8 {
				if st.mineshaft != nil {
					mineshafts = append(mineshafts, st.mineshaft)
				}
				if st.trailRuins != nil {
					trailRuins = append(trailRuins, st.trailRuins)
				}
				if st.stronghold != nil {
					strongholds = append(strongholds, st.stronghold)
				}
			}
			if dist <= 6 {
				if st.mansion != nil {
					mansions = append(mansions, st.mansion)
				}
				if st.monument != nil {
					monuments = append(monuments, st.monument)
				}
				if st.outpost != nil {
					outposts = append(outposts, st.outpost)
				}
				if st.village != nil {
					villages = append(villages, st.village)
				}
			}
			if dist <= 3 && st.shipwreck != nil {
				shipwrecks = append(shipwrecks, st.shipwreck)
			}
			if dist <= 2 {
				if st.desertPyramid != nil {
					desertPyramids = append(desertPyramids, st.desertPyramid)
				}
				if st.igloo != nil {
					igloos = append(igloos, st.igloo)
				}
				if st.jungleTemple != nil {
					jungleTemples = append(jungleTemples, st.jungleTemple)
				}
				if st.swampHut != nil {
					swampHuts = append(swampHuts, st.swampHut)
				}
			}
		}
	}

	if len(mineshafts) > 0 {
		placeMineshaftsForChunk(r, mineshafts, g.seed, cx, cz, false)
	}
	if len(trailRuins) > 0 {
		PlaceJigsawStartsForChunk(r, trailRuins, "minecraft:trail_ruins", 3, g.seed, cx, cz)
	}
	if len(trialChambers) > 0 {
		PlaceJigsawStartsForChunk(r, trialChambers, "minecraft:trial_chambers", 3, g.seed, cx, cz)
	}

	// Step 4 (surface_structures)
	if len(desertPyramids) > 0 {
		PlaceDesertPyramidsForChunk(r, desertPyramids, g.seed, cx, cz)
	}
	if len(igloos) > 0 {
		PlaceIgloosForChunk(r, igloos, g.seed, cx, cz)
	}
	if len(jungleTemples) > 0 {
		PlaceJungleTemplesForChunk(r, jungleTemples, g.seed, cx, cz)
	}
	if len(mansions) > 0 {
		PlaceWoodlandMansionsForChunk(r, mansions, g.seed, cx, cz)
	}
	if len(monuments) > 0 {
		PlaceOceanMonumentsForChunk(r, monuments, g.seed, cx, cz)
	}
	if len(outposts) > 0 {
		PlaceJigsawStartsForChunk(r, outposts, "minecraft:pillager_outpost", 4, g.seed, cx, cz)
	}

	// Ruined portals: PlaceRuinedPortalPiece places into the portal's center chunk
	// and its immediate neighbors, so guard by start key to guarantee once-only placement.
	for sx := cx - 2; sx <= cx+2; sx++ {
		for sz := cz - 2; sz <= cz+2; sz++ {
			sKey := [2]int32{sx, sz}
			if g.portalsPlaced[sKey] {
				continue
			}
			stub, err := RuinedPortalGenerationPoint(g.od, sets, g.seed, sx, sz)
			if err != nil {
				return err
			}
			if stub == nil {
				continue
			}
			// Only place when the portal's center chunk is (cx, cz) so the 3x3
			// region around (cx, cz) covers the entire portal template footprint.
			_, size, err := loadTemplateCached(stub.Template)
			if err != nil {
				return err
			}
			pivot := [3]int{size[0] / 2, 0, size[2] / 2}
			mirror := stub.Mirror
			if mirror == "" {
				mirror = "none"
			}
			minX, _, minZ, maxX, _, maxZ := boundingBoxOf(size, mirror, stub.Rotation, pivot, stub.X, stub.Y, stub.Z)
			centerX := minX + (maxX-minX+1)/2
			centerZ := minZ + (maxZ-minZ+1)/2
			if int32(centerX>>4) != cx || int32(centerZ>>4) != cz {
				continue
			}
			if err := PlaceRuinedPortalPiece(r, stub, g.seed, cx, cz); err != nil {
				return err
			}
			g.portalsPlaced[sKey] = true
		}
	}

	if len(shipwrecks) > 0 {
		for _, sName := range []string{"minecraft:shipwreck", "minecraft:shipwreck_beached"} {
			PlaceShipwrecksForChunk(r, shipwrecks, sName, g.seed, cx, cz)
		}
	}
	if len(swampHuts) > 0 {
		PlaceSwampHutsForChunk(r, swampHuts, g.seed, cx, cz)
	}
	if len(villages) > 0 {
		for _, vName := range []string{
			"minecraft:village_desert",
			"minecraft:village_plains",
			"minecraft:village_savanna",
			"minecraft:village_snowy",
			"minecraft:village_taiga",
		} {
			PlaceJigsawStartsForChunk(r, villages, vName, 4, g.seed, cx, cz)
		}
	}

	// Step 5 (strongholds)
	if len(strongholds) > 0 {
		PlaceStrongholdsForChunk(r, strongholds, g.seed, cx, cz)
	}

	g.structDone[key] = true
	return nil
}

func (g *liveWorldGenerator) ensureOceanRuinPreparedLocked(sets *worldgen.StructureSets, rx, rz int32) (*pendingOceanRuinBatch, error) {
	key := [2]int32{rx, rz}
	if g.oceanRuinScan[key] {
		return g.oceanRuins[key], nil
	}
	g.oceanRuinScan[key] = true
	stub, random, err := OceanRuinGenerationPoint(g.od, sets, g.seed, rx, rz)
	if err != nil || stub == nil {
		return nil, err
	}
	r, err := g.buildRegionLocked(rx, rz, 1)
	if err != nil {
		return nil, err
	}
	r.deferOceanRuinPhysics = true
	if err := r.setSource(rx, rz); err != nil {
		return nil, err
	}
	if err := PlaceOceanRuinPieces(r, random, stub, g.seed); err != nil {
		return nil, err
	}
	var batch *pendingOceanRuinBatch
	if len(r.pendingOceanRuins) > 0 {
		batch = r.pendingOceanRuins[0]
		g.oceanRuins[key] = batch
	}
	g.harvestPostProcessLocked(r)
	return batch, nil
}

// ensureDecoratedLocked executes source chunk (sx, sz)'s FEATURES pass AT MOST
// ONCE directly into the live shared 3x3 proto-chunks around (sx, sz).
func (g *liveWorldGenerator) ensureDecoratedLocked(sx, sz int32) error {
	key := [2]int32{sx, sz}
	if g.decorated[key] {
		return nil
	}
	for cx := sx - 1; cx <= sx+1; cx++ {
		for cz := sz - 1; cz <= sz+1; cz++ {
			if err := g.ensureChunkStructuresLocked(cx, cz); err != nil {
				return err
			}
		}
	}

	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return err
	}
	r, err := g.buildRegionLocked(sx, sz, 1)
	if err != nil {
		return err
	}
	defer g.harvestPostProcessLocked(r)

	r.deferOceanRuinPhysics = true
	r.deferAncientCities = true
	r.setExpectedSpringPasses(1)

	// Attach any ocean ruins whose start is within radius 2 of (sx, sz) so
	// placePendingOceanRuinsForChunk places pieces clipped to (sx, sz).
	for rx := sx - 2; rx <= sx+2; rx++ {
		for rz := sz - 2; rz <= sz+2; rz++ {
			batch, err := g.ensureOceanRuinPreparedLocked(sets, rx, rz)
			if err != nil {
				return err
			}
			if batch != nil {
				r.pendingOceanRuins = append(r.pendingOceanRuins, batch)
			}
		}
	}
	// Attach ancient cities whose start is within radius 10 of (sx, sz).
	for ax := sx - 10; ax <= sx+10; ax++ {
		for az := sz - 10; az <= sz+10; az++ {
			st, err := g.getStructureStartsLocked(sets, ax, az)
			if err != nil {
				return err
			}
			if st != nil && st.ancientCity != nil {
				r.pendingAncientCities = append(r.pendingAncientCities, st.ancientCity)
			}
		}
	}

	if err := r.setSource(sx, sz); err != nil {
		return err
	}
	r.placePendingOceanRuinsForChunk(sx, sz)
	if err := r.placeScheduledLakes(g.seed); err != nil {
		return fmt.Errorf("world: live lakes (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledGeodes(g.seed); err != nil {
		return fmt.Errorf("world: live geodes (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledMonsterRooms(g.seed); err != nil {
		return fmt.Errorf("world: live monster rooms (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledSurfaceStructures(g.seed); err != nil {
		return fmt.Errorf("world: live surface structures (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledUndergroundOresStage(g.seed); err != nil {
		return fmt.Errorf("world: live underground ores (%d,%d): %w", sx, sz, err)
	}
	r.placePendingAncientCitiesForChunk(g.seed, sx, sz)
	if err := r.placeScheduledUndergroundDecoration(g.seed); err != nil {
		return fmt.Errorf("world: live underground decoration (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledSprings(g.seed); err != nil {
		return fmt.Errorf("world: live springs (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledVegetationPatches(g.seed); err != nil {
		return fmt.Errorf("world: live vegetation (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledFreezeTopLayer(g.seed); err != nil {
		return fmt.Errorf("world: live freeze top layer (%d,%d): %w", sx, sz, err)
	}
	if len(r.deferredOceanRuinWritten) > 0 {
		applyOceanRuinPhysics(r, r.deferredOceanRuinWritten)
		r.deferredOceanRuinWritten = nil
	}

	g.decorated[key] = true
	return nil
}

func (g *liveWorldGenerator) finalizeTargetLocked(targetX, targetZ int32) (*Chunk, error) {
	// Ensure all 9 sources that can write into (targetX, targetZ) have executed
	// their single FEATURES pass.
	for sx := targetX - 1; sx <= targetX+1; sx++ {
		for sz := targetZ - 1; sz <= targetZ+1; sz++ {
			if err := g.ensureDecoratedLocked(sx, sz); err != nil {
				return nil, err
			}
		}
	}

	// Run deferred post-processing positions belonging to (targetX, targetZ)
	// against its fully-decorated 3x3 neighborhood.
	targetKey := [2]int32{targetX, targetZ}
	tp := g.proto[targetKey]
	if tp == nil {
		// Re-request of an already-finalized and evicted chunk (for example,
		// after an in-memory LRU eviction without an on-disk store). Fall back
		// cleanly to the stateless region generator for this coordinate.
		if g.finalized[targetKey] {
			fb := vanillaRegionGeneratorFromInputs(g.seed, g.od, g.fluidPicker, g.veins, g.carver, g.terrain, decorationSources)
			return fb(targetX, targetZ), nil
		}
		return nil, fmt.Errorf("world: live generator missing target proto chunk (%d,%d)", targetX, targetZ)
	}
	if len(tp.postProcess) > 0 {
		r, err := g.buildRegionLocked(targetX, targetZ, 1)
		if err != nil {
			return nil, err
		}
		sort.Slice(tp.postProcess, func(i, j int) bool {
			if tp.postProcess[i][0] != tp.postProcess[j][0] {
				return tp.postProcess[i][0] < tp.postProcess[j][0]
			}
			if tp.postProcess[i][1] != tp.postProcess[j][1] {
				return tp.postProcess[i][1] < tp.postProcess[j][1]
			}
			return tp.postProcess[i][2] < tp.postProcess[j][2]
		})
		r.postProcessPositions = tp.postProcess
		r.runPostProcessing(nil)
		tp.postProcess = nil
		tp.postProcSeen = nil
	}

	g.finalized[targetKey] = true
	// Return an isolated snapshot so Cache/gameplay edits never race with
	// neighboring chunks that still read tp.chunk during their own FEATURES or
	// post-processing stages.
	out, _ := tp.chunk.snapshot()

	// Evict any proto-chunks in the 3x3 around (targetX, targetZ) whose entire
	// 3x3 neighborhood is now finalized and therefore can never be read or
	// written again.
	for px := targetX - 1; px <= targetX+1; px++ {
		for pz := targetZ - 1; pz <= targetZ+1; pz++ {
			g.maybeEvictProtoLocked(px, pz)
		}
	}
	return out, nil
}

func (g *liveWorldGenerator) maybeEvictProtoLocked(px, pz int32) {
	key := [2]int32{px, pz}
	if g.proto[key] == nil {
		return
	}
	for nx := px - 1; nx <= px+1; nx++ {
		for nz := pz - 1; nz <= pz+1; nz++ {
			if !g.finalized[[2]int32{nx, nz}] {
				return
			}
		}
	}
	delete(g.proto, key)
}
