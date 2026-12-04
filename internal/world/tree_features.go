package world

import (
	"errors"
	"fmt"
	"sync"

	"regionio/internal/worldgen"
)

// placeTree is TreeFeature.doPlace run against the region: sample the heights, test
// the world bounds, measure how much of the trunk actually fits, then place.
//
// The order of the first three is the order in the bytecode, and it is the whole
// reason this cannot be written as "check, then place". getTreeHeight, foliageHeight
// and foliageRadius are all sampled before anything is tested, so a tree that is
// refused by the bounds test has still spent its draws - and the tree's neighbours in
// the same feature have already been positioned from them. trees.go did the opposite:
// it drew positions, tested, and dropped the tree, which desynchronised the rest of
// the chunk's decoration for 23 of the 39 configured trees.
func (r *decorationRegion) placeTree(set *worldgen.FeatureSet, random worldgen.RandomSource, position worldgen.FeaturePosition, config worldgen.TreeFeatureConfig) error {
	_, err := r.placeTreeWithResult(set, random, position, config)
	return err
}

func (r *decorationRegion) placeTreeWithResult(set *worldgen.FeatureSet, random worldgen.RandomSource, position worldgen.FeaturePosition, config worldgen.TreeFeatureConfig) (bool, error) {
	planter := acquireTreePlacer(r, set, random, config)
	defer releaseTreePlacer(planter)
	if err := planter.sampleHeights(); err != nil {
		return false, err
	}
	// Checked here rather than discovered halfway: sampleHeights has already spent the
	// tree's own draws by this point - vanilla spends them the same way - but nothing has
	// been written, so a tree this build cannot finish leaves no trace in the world.
	if err := planter.supportsAllParts(); err != nil {
		return false, err
	}

	trunkOriginY := position.Y
	if len(config.RootPlacer) > 0 {
		var err error
		trunkOriginY, err = planter.sampleTrunkOriginY(position.Y)
		if err != nil {
			return false, err
		}
	}

	// doPlace's y test, with the sampled trunk height rather than the clamped one:
	// low = min(origin, trunkOrigin) and high = max(origin, trunkOrigin) + trunkHeight + 1.
	lowY := min(position.Y, trunkOriginY)
	highY := max(position.Y, trunkOriginY) + planter.trunkHeight + 1
	if lowY < MinY+1 || highY > MinY+WorldHeight-1+1 {
		return false, nil
	}

	free := planter.maxFreeTreeHeight(worldgen.FeaturePosition{X: position.X, Y: trunkOriginY, Z: position.Z})
	// doPlace's clip test, read at 154-180: proceed only when the free height is the
	// whole trunk, or when minimum_size names a min_clipped_height the remainder still
	// clears. An absent min_clipped_height is not "no constraint" - OptionalInt.isEmpty
	// jumps straight to the return false at 179 - and 33 of the pack's 39 tree configs,
	// every dark oak and pale oak among them, name none. So a trunk that a ceiling cut
	// short is refused outright there, while the configs with an explicit floor (the six
	// fancy oak ones, at 4) may keep the stub.
	if free < planter.trunkHeight {
		if clipped, ok := config.MinimumSize.MinClippedHeight(); !ok || free < clipped {
			return false, nil
		}
	}
	// From here the trunk height that matters is the free one. The foliage height and
	// radius were sampled from the sampled height and are not recomputed.
	planter.trunkHeight = free
	if len(config.RootPlacer) > 0 {
		ok, err := planter.placeMangroveRoots(position, trunkOriginY)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	if err := planter.placeTrunk(position.X, trunkOriginY, position.Z); err != nil {
		return false, err
	}
	if len(planter.placements) == 0 {
		return false, nil
	}
	// TreeFeature.place runs decorators before updateLeaves and
	// StructureTemplate.updateShapeAtEdge, recording decorator positions into
	// the shape box so leaf distance and boundary shape updates match vanilla.
	err := planter.placeDecorators(set)
	var part *unmodelledPart
	if errors.As(err, &part) && part.kind == "tree_decorator" {
		noteNotReplayed(part.kind + ":" + part.name)
		err = nil
	}
	if err != nil {
		return false, err
	}
	planter.settleLeavesAndUpdateEdge()
	return len(planter.placements) > 0, nil
}

// treeLeafScratch pools the dense bounding-box grid, Java HashSet buckets,
// stamped queue marker array, and ping-pong tick queues used by
// settleLeavesAndUpdateEdge so normal tree placement does zero heap allocations.
type treeLeafScratch struct {
	grid    []uint8
	qStamp  []uint32
	stamp   uint32
	logsSet fastJavaHashMap
	lists   [7]fastJavaHashMap
	queueA  []pos3
	queueB  []pos3
}

var treeLeafScratchPool = sync.Pool{
	New: func() any {
		return &treeLeafScratch{
			grid:   make([]uint8, 4096),
			qStamp: make([]uint32, 8192),
			queueA: make([]pos3, 0, 256),
			queueB: make([]pos3, 0, 256),
		}
	},
}

func releaseTreeLeafScratch(sc *treeLeafScratch) {
	sc.logsSet.reset()
	for i := range sc.lists {
		sc.lists[i].reset()
	}
	if cap(sc.grid) > 65536 {
		sc.grid = make([]uint8, 4096)
	}
	if cap(sc.qStamp) > 131072 {
		sc.qStamp = make([]uint32, 8192)
		sc.stamp = 0
	}
	if cap(sc.queueA) > 4096 {
		sc.queueA = make([]pos3, 0, 256)
	} else {
		sc.queueA = sc.queueA[:0]
	}
	if cap(sc.queueB) > 4096 {
		sc.queueB = make([]pos3, 0, 256)
	} else {
		sc.queueB = sc.queueB[:0]
	}
	treeLeafScratchPool.Put(sc)
}

// settleLeavesAndUpdateEdge executes TreeFeature.updateLeaves, the boundary
// LeavesBlock tick wave, and StructureTemplate.updateShapeAtEdge using pooled
// dense 3D bounding-box arrays for 100% bit-exact parity with applyLeafDistance
// + updateShapeAtEdge at a fraction of the CPU and allocation cost.
func (t *treePlacer) settleLeavesAndUpdateEdge() {
	minX, maxX, minY, maxY, minZ, maxZ, hasBounds := t.placementBounds()
	if !hasBounds {
		return
	}
	sx := maxX - minX + 1
	sy := maxY - minY + 1
	sz := maxZ - minZ + 1
	vol := sx * sy * sz
	if vol <= 0 || vol > 65536 {
		settled := t.applyLeafDistance()
		t.updateShapeAtEdge(settled)
		return
	}

	tags := t.ensureTags()
	r := t.r
	sc := treeLeafScratchPool.Get().(*treeLeafScratch)
	defer releaseTreeLeafScratch(sc)

	if len(sc.grid) < vol {
		sc.grid = make([]uint8, vol)
	}
	grid := sc.grid[:vol]
	clear(grid)

	distanceOfState := func(st uint16) int {
		if int(st) < totalBlockStates {
			tf := tags.tagFlags[st]
			if tf&tfLog != 0 {
				return 0
			}
			if tf&tfLeaf != 0 {
				if d := treeLeafStoredDist[st]; d != 0 {
					return int(d)
				}
			}
		}
		return 7
	}

	// Phase 1: runTreeUpdateLeaves (or fallen-tree filled set).
	if t.isFallenTree {
		for _, p := range t.placements {
			if p.isLog || p.isRoot {
				grid[((p.x-minX)*sy+(p.y-minY))*sz+(p.z-minZ)] = 1
			}
		}
		for _, c := range t.decorations {
			grid[((c.x-minX)*sy+(c.y-minY))*sz+(c.z-minZ)] = 1
		}
	} else {
		logsSet := &sc.logsSet
		for _, p := range t.placements {
			if p.isRoot {
				grid[((p.x-minX)*sy+(p.y-minY))*sz+(p.z-minZ)] = 1
				continue
			}
			if p.isLog {
				logsSet.add([3]int{p.x, p.y, p.z})
			}
		}
		for _, c := range t.decorations {
			grid[((c.x-minX)*sy+(c.y-minY))*sz+(c.z-minZ)] = 1
		}
		lists := &sc.lists
		logNodes := logsSet.nodes
		for _, b := range logsSet.tab {
			for e := b; e != 0; e = logNodes[e-1].next {
				lists[0].add(logNodes[e-1].pos)
			}
		}
		k := 0
		for {
			for k < 7 && lists[k].isEmpty() {
				k++
			}
			if k >= 7 {
				break
			}
			raw, ok := lists[k].popFirst()
			if !ok {
				break
			}
			px, py, pz := raw[0], raw[1], raw[2]
			dx0, dy0, dz0 := px-minX, py-minY, pz-minZ
			if uint(dx0) >= uint(sx) || uint(dy0) >= uint(sy) || uint(dz0) >= uint(sz) {
				continue
			}
			if k != 0 {
				st := r.getBlock(px, py, pz)
				if int(st) < totalBlockStates && tags.tagFlags[st]&tfLeaf != 0 {
					if li := treeLeafStateIdx[st]; li != 0 {
						if updated := treeLeafDistVariants[li-1][k]; updated != 0 && updated != st {
							r.setBlock(px, py, pz, updated)
						}
					}
				}
			}
			grid[(dx0*sy+dy0)*sz+dz0] = 1
			for _, dir := range treeEdgeDirs {
				nx, ny, nz := px+dir.dx, py+dir.dy, pz+dir.dz
				ndx, ndy, ndz := nx-minX, ny-minY, nz-minZ
				if uint(ndx) >= uint(sx) || uint(ndy) >= uint(sy) || uint(ndz) >= uint(sz) {
					continue
				}
				if grid[(ndx*sy+ndy)*sz+ndz] != 0 {
					continue
				}
				st := r.getBlock(nx, ny, nz)
				if int(st) >= totalBlockStates {
					continue
				}
				tf := tags.tagFlags[st]
				var opt int
				if tf&tfLog != 0 {
					opt = 0
				} else if tf&tfLeaf != 0 {
					d := treeLeafStoredDist[st]
					if d == 0 {
						continue
					}
					opt = int(d)
				} else {
					continue
				}
				newDist := k + 1
				if opt < newDist {
					newDist = opt
				}
				if newDist < 7 {
					lists[newDist].add([3]int{nx, ny, nz})
					if newDist < k {
						k = newDist
					}
				}
			}
		}
	}

	// Phase 2: settleEdgeLeafTicks in exact (x, y, z) sortPos3Order.
	const pad = 2
	qMinX, qMinY, qMinZ := minX-pad, minY-pad, minZ-pad
	qSX, qSY, qSZ := sx+2*pad, sy+2*pad, sz+2*pad
	qVol := qSX * qSY * qSZ
	if len(sc.qStamp) < qVol {
		sc.qStamp = make([]uint32, qVol)
		sc.stamp = 0
	}
	qStamp := sc.qStamp[:qVol]
	sc.stamp++
	if sc.stamp == 0 {
		clear(sc.qStamp)
		sc.stamp = 1
	}
	stamp := sc.stamp
	var overflowQueued map[pos3]bool

	isQueued := func(x, y, z int) bool {
		qx, qy, qz := x-qMinX, y-qMinY, z-qMinZ
		if uint(qx) < uint(qSX) && uint(qy) < uint(qSY) && uint(qz) < uint(qSZ) {
			return qStamp[(qx*qSY+qy)*qSZ+qz] == stamp
		}
		return overflowQueued != nil && overflowQueued[pos3{x, y, z}]
	}
	markQueued := func(x, y, z int) {
		qx, qy, qz := x-qMinX, y-qMinY, z-qMinZ
		if uint(qx) < uint(qSX) && uint(qy) < uint(qSY) && uint(qz) < uint(qSZ) {
			qStamp[(qx*qSY+qy)*qSZ+qz] = stamp
			return
		}
		if overflowQueued == nil {
			overflowQueued = make(map[pos3]bool, 16)
		}
		overflowQueued[pos3{x, y, z}] = true
	}

	queue := sc.queueA[:0]
	nextQueue := sc.queueB[:0]

	idx := 0
	for x := minX; x <= maxX; x++ {
		for y := minY; y <= maxY; y++ {
			for z := minZ; z <= maxZ; z++ {
				if grid[idx] == 0 {
					idx++
					continue
				}
				idx++
				stA := r.getBlock(x, y, z)
				isLeafA := int(stA) < totalBlockStates && tags.tagFlags[stA]&tfLeaf != 0
				distA := -1
				aQueued := false
				for _, dir := range treeEdgeDirs {
					bx, by, bz := x+dir.dx, y+dir.dy, z+dir.dz
					bdx, bdy, bdz := bx-minX, by-minY, bz-minZ
					if uint(bdx) < uint(sx) && uint(bdy) < uint(sy) && uint(bdz) < uint(sz) {
						if grid[(bdx*sy+bdy)*sz+bdz] != 0 {
							continue
						}
					}
					stB := r.getBlock(bx, by, bz)
					if isLeafA && !aQueued {
						if isQueued(x, y, z) {
							aQueued = true
						} else {
							distB := distanceOfState(stB)
							if !(distB == 0 && treeLeafStoredDist[stA] == 1) {
								markQueued(x, y, z)
								queue = append(queue, pos3{x, y, z})
								aQueued = true
							}
						}
					}
					if int(stB) < totalBlockStates && tags.tagFlags[stB]&tfLeaf != 0 && !isQueued(bx, by, bz) {
						if distA < 0 {
							distA = distanceOfState(stA)
						}
						if !(distA == 0 && treeLeafStoredDist[stB] == 1) {
							markQueued(bx, by, bz)
							queue = append(queue, pos3{bx, by, bz})
						}
					}
				}
			}
		}
	}

	for tick := 0; tick < 32 && len(queue) > 0; tick++ {
		batch := queue
		queue = nextQueue[:0]
		nextQueue = batch
		sc.stamp++
		if sc.stamp == 0 {
			clear(sc.qStamp)
			sc.stamp = 1
		}
		stamp = sc.stamp
		if overflowQueued != nil {
			clear(overflowQueued)
		}
		for _, p := range batch {
			st := r.getBlock(p.x, p.y, p.z)
			if int(st) >= totalBlockStates || tags.tagFlags[st]&tfLeaf == 0 {
				continue
			}
			best := 7
			for _, dir := range treeEdgeDirs {
				d := distanceOfState(r.getBlock(p.x+dir.dx, p.y+dir.dy, p.z+dir.dz)) + 1
				if d < best {
					best = d
				}
			}
			stored := int(treeLeafStoredDist[st])
			if stored == 0 {
				stored = 7
			}
			if best == stored {
				continue
			}
			li := treeLeafStateIdx[st]
			if li == 0 {
				continue
			}
			updated := treeLeafDistVariants[li-1][best]
			if updated == 0 || updated == st || !r.setBlock(p.x, p.y, p.z, updated) {
				continue
			}
			for _, dir := range treeEdgeDirs {
				nx, ny, nz := p.x+dir.dx, p.y+dir.dy, p.z+dir.dz
				if isQueued(nx, ny, nz) {
					continue
				}
				nbSt := r.getBlock(nx, ny, nz)
				if int(nbSt) < totalBlockStates && tags.tagFlags[nbSt]&tfLeaf != 0 {
					markQueued(nx, ny, nz)
					queue = append(queue, pos3{nx, ny, nz})
				}
			}
		}
	}
	sc.queueA = queue
	sc.queueB = nextQueue

	// Phase 3: updateShapeAtEdge in exact (x, y, z) sortPos3Order.
	// Only pale_moss_carpet, pale_hanging_moss, and double plants (treeFlagEdgeCare)
	// can ever change state in treeEdgeUpdatedState; all other cells skip it directly.
	idx = 0
	for x := minX; x <= maxX; x++ {
		for y := minY; y <= maxY; y++ {
			for z := minZ; z <= maxZ; z++ {
				if grid[idx] == 0 {
					idx++
					continue
				}
				idx++
				curA := r.getBlock(x, y, z)
				aCare := int(curA) < totalBlockStates && treeStaticFlags[curA]&treeFlagEdgeCare != 0
				posA := pos3{x, y, z}
				for _, dir := range treeEdgeDirs {
					bx, by, bz := x+dir.dx, y+dir.dy, z+dir.dz
					bdx, bdy, bdz := bx-minX, by-minY, bz-minZ
					if uint(bdx) < uint(sx) && uint(bdy) < uint(sy) && uint(bdz) < uint(sz) {
						if grid[(bdx*sy+bdy)*sz+bdz] != 0 {
							continue
						}
					}
					posB := pos3{bx, by, bz}
					if aCare {
						if newA, changed := r.treeEdgeUpdatedState(t.set, posA, dir.name, posB); changed {
							r.setBlock(x, y, z, newA)
							curA = newA
							aCare = int(curA) < totalBlockStates && treeStaticFlags[curA]&treeFlagEdgeCare != 0
						}
					}
					curB := r.getBlock(bx, by, bz)
					if int(curB) < totalBlockStates && treeStaticFlags[curB]&treeFlagEdgeCare != 0 {
						if newB, changed := r.treeEdgeUpdatedState(t.set, posB, dir.opposite, posA); changed {
							r.setBlock(bx, by, bz, newB)
						}
					}
				}
			}
		}
	}
}

// maxFreeTreeHeight is TreeFeature.getMaxFreeTreeHeight: the tallest prefix of the
// trunk whose every row, widened by minimum_size, is free - and free means placeable,
// or a vine the config tolerates. It consumes no draws.
func (t *treePlacer) maxFreeTreeHeight(position worldgen.FeaturePosition) int {
	// The probe reaches one row ABOVE the requested trunk (12-17: j <= height + 1), so
	// a canopy with no room to open out shortens the trunk as well - which, with the
	// -2 below, is how vanilla lands the whole crown one block down rather than
	// refusing the tree.
	tags := t.ensureTags()
	ignoreVines := t.config.IgnoreVines
	upwards := t.config.TrunkPlacer.Type == "minecraft:upwards_branching_trunk_placer"
	var growThrough *[totalBlockStates]bool
	if upwards {
		if !t.growThroughLoaded {
			t.growThroughLoaded = true
			if raw, ok := t.config.TrunkPlacer.Fields["can_grow_through"]; ok {
				if tbl, err := tags.getBlockListOrTagTable(raw); err == nil {
					t.growThroughTbl = tbl
				}
			}
		}
		growThrough = t.growThroughTbl
	}
	for height := 0; height <= t.trunkHeight+1; height++ {
		// The arguments are passed to the placer in the other order from the
		// declaration, and the implementations read the second one - the y offset.
		span := t.config.MinimumSize.SizeAtHeight(t.trunkHeight, height)
		y := position.Y + height
		for dx := -span; dx <= span; dx++ {
			x := position.X + dx
			for dz := -span; dz <= span; dz++ {
				id := t.r.getBlock(x, y, position.Z+dz)
				if isAirState(id) {
					continue
				}
				if int(id) >= totalBlockStates {
					return height - 2
				}
				free := tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees|tfLog) != 0 ||
					(growThrough != nil && growThrough[id])
				if !free || (!ignoreVines && treeStaticFlags[id]&treeFlagVine != 0) {
					return height - 2
				}
			}
		}
	}
	return t.trunkHeight
}

// isVine is TreeFeature.isVine: the block itself, not a tag.
func (t *treePlacer) isVine(x, y, z int) bool {
	initTreeStaticTables()
	id := t.stateAt(x, y, z)
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagVine != 0
}

// placeTreeSelector is RandomSelectorFeature.place: one nextFloat per entry tried in
// list order - not one draw shared between them, and not a cumulative walk - and the
// default when none of them wins.
//
// The chosen reference is a placed feature, so its own placement modifiers run, with
// the same random and no reseed. For taiga that is what applies the would_survive
// sapling test on spruce_checked; for plains the entries are inline with an empty
// modifier list, so nothing is applied.
func (r *decorationRegion) placeTreeSelector(set *worldgen.FeatureSet, random worldgen.RandomSource, position worldgen.FeaturePosition, name string, context worldgen.PlacementContext) error {
	config, err := set.RandomSelector(name)
	if err != nil {
		return err
	}
	for _, entry := range config.Features {
		if random.NextFloat() >= entry.Chance {
			continue
		}
		return r.placePlacedRef(set, random, position, entry.Feature, context)
	}
	return r.placePlacedRef(set, random, position, config.Default, context)
}

// placePlacedRef resolves a placed-feature reference: by name through the registry,
// which applies its modifiers, and then down to whatever it configures.
func (r *decorationRegion) placePlacedRef(set *worldgen.FeatureSet, random worldgen.RandomSource, position worldgen.FeaturePosition, ref worldgen.FeatureRef, context worldgen.PlacementContext) error {
	if _, ok := set.Placed[ref.Name]; !ok {
		if len(ref.Placement) != 0 {
			return set.ForEachPlacementModifiers(ref.Name, ref.Placement, random, position, context, func(next worldgen.FeaturePosition) error {
				return r.placeConfiguredVegetation(set, random, next, ref.Name, context)
			})
		}
		return r.placeConfiguredVegetation(set, random, position, ref.Name, context)
	}
	placed := set.Placed[ref.Name]
	return set.ForEachPlacementPosition(ref.Name, random, position, context, func(next worldgen.FeaturePosition) error {
		return r.placeConfiguredVegetation(set, random, next, placed.Feature, context)
	})
}

// placeConfiguredVegetation runs one configured feature's own placement, reached from
// a scheduler arm or from a selector. It is the recursive half of the stage-9 dispatch,
// and it is where an unmodelled configured type becomes an error instead of a no-op.
func (r *decorationRegion) placeConfiguredVegetation(set *worldgen.FeatureSet, random worldgen.RandomSource, position worldgen.FeaturePosition, name string, context worldgen.PlacementContext) error {
	configured, ok := set.LookupConfigured(name)
	if !ok {
		return nil
	}
	switch configured.Type {
	case "minecraft:tree":
		config, err := set.Tree(name)
		if err != nil {
			return err
		}
		err = r.placeTree(set, random, position, config)
		var part *unmodelledPart
		if errors.As(err, &part) {
			// A placer or decorator this build has not read, reached through a chain
			// that a neighbouring biome scheduled. Counted and skipped rather than
			// fatal: region generation covers 5x5 chunks, so one un-modelled tree in a
			// border forest must not lose the taiga chunk being generated.
			noteNotReplayed(part.kind + ":" + part.name)
			return nil
		}
		return err
	case "minecraft:random_selector":
		return r.placeTreeSelector(set, random, position, name, context)
	case "minecraft:simple_block":
		config, err := set.SimpleBlock(name)
		if err != nil {
			return err
		}
		r.placeSimpleBlockFeature(random, position, config, set)
		return nil
	case "minecraft:block_column":
		config, err := set.BlockColumn(name)
		if err != nil {
			return err
		}
		r.placeBlockColumn(random, position, config, set)
		return nil
	case "minecraft:huge_red_mushroom", "minecraft:huge_brown_mushroom":
		config, err := set.HugeMushroom(name)
		if err != nil {
			return err
		}
		return r.placeHugeMushroom(set, random, position, configured.Type, config)
	case "minecraft:fallen_tree":
		config, err := set.FallenTree(name)
		if err != nil {
			return err
		}
		err = r.placeFallenTree(set, random, position, config)
		var part *unmodelledPart
		if errors.As(err, &part) {
			noteNotReplayed(part.kind + ":" + part.name)
			return nil
		}
		return err
	case "minecraft:multiface_growth":
		config, err := set.MultifaceGrowth(name)
		if err != nil {
			return err
		}
		r.placeMultifaceGrowth(set, random, position, config)
		return nil
	case "minecraft:vines":
		r.placeVines(position)
		return nil
	case "minecraft:bamboo":
		config, err := set.Probability(name)
		if err != nil {
			return err
		}
		r.placeBamboo(random, position, config.Probability, set)
		return nil
	case "minecraft:root_system":
		config, err := set.RootSystem(name)
		if err != nil {
			return err
		}
		r.placeRootSystem(random, position, config, set)
		return nil
	case "minecraft:sea_pickle":
		config, err := set.Count(name)
		if err != nil {
			return err
		}
		r.placeSeaPickle(random, position, config, set)
		return nil
	case "minecraft:coral_tree", "minecraft:coral_claw", "minecraft:coral_mushroom":
		r.placeCoralFeature(random, position, configured.Type, set)
		return nil
	case "minecraft:sculk_patch":
		config, err := set.SculkPatch(name)
		if err != nil {
			return err
		}
		r.placeSculkPatch(set, random, position, config)
		return nil
	case "minecraft:dripstone_cluster":
		config, err := set.DripstoneCluster(name)
		if err != nil {
			return err
		}
		r.placeDripstoneCluster(set, random, position, config)
		return nil
	case "minecraft:pointed_dripstone":
		config, err := set.PointedDripstone(name)
		if err != nil {
			return err
		}
		r.placePointedDripstone(set, random, position, config)
		return nil
	case "minecraft:vegetation_patch", "minecraft:waterlogged_vegetation_patch":
		config, err := set.VegetationPatch(name)
		if err != nil {
			return err
		}
		r.placeVegetationPatch(random, position, config, set, configured.Type == "minecraft:waterlogged_vegetation_patch")
		return nil
	case "minecraft:simple_random_selector":
		config, err := set.SimpleRandomSelector(name)
		if err != nil {
			return err
		}
		r.placeSimpleRandomSelector(random, position, config, set)
		return nil
	case "minecraft:random_boolean_selector":
		config, err := set.RandomBooleanSelector(name)
		if err != nil {
			return err
		}
		chosen := config.FeatureFalse
		if random.NextBoolean() {
			chosen = config.FeatureTrue
		}
		r.placeFeatureRef(random, position, chosen, set)
		return nil
	case "minecraft:huge_fungus",
		"minecraft:weeping_vines", "minecraft:twisting_vines",
		"minecraft:iceberg", "minecraft:block_pile", "minecraft:delta_feature",
		"minecraft:glowstone_blob", "minecraft:coral_plant",
		"minecraft:chorus_plant", "minecraft:feature_rules":
		// Selected by a chain this build does replay, in a biome this pass does not
		// cover. Counted rather than dropped: the previous behaviour was to fall off
		// the end of a switch and place nothing with no trace, which is how the kelp
		// and seagrass gap stayed invisible long enough to corrupt the clay reading.
		noteNotReplayed(configured.Type)
		return nil
	}
	return fmt.Errorf("world: configured feature %q of type %q is reached from a tree selector but not replayed", name, configured.Type)
}

// placeHugeMushroom is AbstractHugeMushroomFeature.place with HugeRedMushroomFeature
// and HugeBrownMushroomFeature's getTreeRadiusForHeight and makeCap implementations.
//
// As in TreeFeature, getTreeHeight(random) runs BEFORE isValidPosition, so a rejected
// mushroom still consumes its two height draws (nextInt(3)+4, then nextInt(12)==0).
// In isValidPosition, vanilla calls getTreeRadiusForHeight(-1, -1, foliageRadius, dy):
// passing -1 as the second parameter means HugeRedMushroomFeature's dy < treeHeight and
// dy == treeHeight branches are both false for dy >= 0, so red mushrooms check only a
// radius-0 stem column, while brown mushrooms check radius 0 for dy <= 3 and
// foliageRadius above.
func (r *decorationRegion) placeHugeMushroom(set *worldgen.FeatureSet, random worldgen.RandomSource, origin worldgen.FeaturePosition, kind string, config worldgen.HugeMushroomFeatureConfig) error {
	height := int(random.NextIntN(3)) + 4
	if random.NextIntN(12) == 0 {
		height *= 2
	}
	if origin.Y < MinY+1 || origin.Y+height+1 > MinY+WorldHeight-1 {
		return nil
	}
	ok, err := r.testBlockPredicate(set, config.CanPlaceOn, worldgen.FeaturePosition{X: origin.X, Y: origin.Y - 1, Z: origin.Z})
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	tags := getTreeFeatureCache(set)
	for dy := 0; dy <= height; dy++ {
		radius := 0
		if kind == "minecraft:huge_brown_mushroom" && dy > 3 {
			radius = config.FoliageRadius
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				state := r.getBlock(origin.X+dx, origin.Y+dy, origin.Z+dz)
				if isAirState(state) {
					continue
				}
				if int(state) >= totalBlockStates || tags.tagFlags[state]&tfLeaf == 0 {
					return nil
				}
			}
		}
	}
	capProv, err := tags.getCompiledStateProvider(config.CapProvider)
	if err != nil {
		return err
	}
	stemProv, err := tags.getCompiledStateProvider(config.StemProvider)
	if err != nil {
		return err
	}
	if kind == "minecraft:huge_red_mushroom" {
		for dy := height - 3; dy <= height; dy++ {
			radius := config.FoliageRadius
			if dy >= height {
				radius = config.FoliageRadius - 1
			}
			inner := config.FoliageRadius - 2
			for dx := -radius; dx <= radius; dx++ {
				for dz := -radius; dz <= radius; dz++ {
					isMinX := dx == -radius
					isMaxX := dx == radius
					isMinZ := dz == -radius
					isMaxZ := dz == radius
					edgeX := isMinX || isMaxX
					edgeZ := isMinZ || isMaxZ
					if dy < height && edgeX == edgeZ {
						continue
					}
					state, err := r.sampleCompiledStateProvider(set, capProv, random, origin)
					if err != nil {
						return err
					}
					state = withHugeMushroomFaces(state, true, dy >= height-1, dx < -inner, dx > inner, dz < -inner, dz > inner)
					r.placeMushroomBlockFast(tags, origin.X+dx, origin.Y+dy, origin.Z+dz, state)
				}
			}
		}
	} else {
		radius := config.FoliageRadius
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				isMinX := dx == -radius
				isMaxX := dx == radius
				isMinZ := dz == -radius
				isMaxZ := dz == radius
				edgeX := isMinX || isMaxX
				edgeZ := isMinZ || isMaxZ
				if edgeX && edgeZ {
					continue
				}
				west := isMinX || (edgeZ && dx == 1-radius)
				east := isMaxX || (edgeZ && dx == radius-1)
				north := isMinZ || (edgeX && dz == 1-radius)
				south := isMaxZ || (edgeX && dz == radius-1)
				state, err := r.sampleCompiledStateProvider(set, capProv, random, origin)
				if err != nil {
					return err
				}
				state = withHugeMushroomFaces(state, false, false, west, east, north, south)
				r.placeMushroomBlockFast(tags, origin.X+dx, origin.Y+height, origin.Z+dz, state)
			}
		}
	}
	for dy := 0; dy < height; dy++ {
		state, err := r.sampleCompiledStateProvider(set, stemProv, random, origin)
		if err != nil {
			return err
		}
		r.placeMushroomBlockFast(tags, origin.X, origin.Y+dy, origin.Z, state)
	}
	return nil
}

func (r *decorationRegion) placeMushroomBlock(set *worldgen.FeatureSet, x, y, z int, state uint16) {
	r.placeMushroomBlockFast(getTreeFeatureCache(set), x, y, z, state)
}

func (r *decorationRegion) placeMushroomBlockFast(tags *treeFeatureCache, x, y, z int, state uint16) {
	existing := r.getBlock(x, y, z)
	if isAirState(existing) || (int(existing) < totalBlockStates && tags.tagFlags[existing]&tfReplaceableByMushrooms != 0) {
		r.setBlock(x, y, z, state)
	}
}

func withHugeMushroomFaces(state uint16, setUp, up, west, east, north, south bool) uint16 {
	initTreeStaticTables()
	if int(state) < totalBlockStates {
		if mIdx := treeMushroomBlockIdx[state]; mIdx != 0 {
			bits := treeMushroomBaseBits[state]
			if setUp {
				if up {
					bits |= 2
				} else {
					bits &^= 2
				}
			}
			if west {
				bits |= 4
			}
			if east {
				bits |= 8
			}
			if north {
				bits |= 16
			}
			if south {
				bits |= 32
			}
			if resolved := treeMushroomFaceTable[mIdx][bits]; resolved != 0 {
				return resolved
			}
		}
	}
	name, ok := stateByID(state)
	if !ok {
		return state
	}
	for _, prop := range [4]string{"west", "east", "north", "south"} {
		if _, has := name.Properties[prop]; !has {
			return state
		}
	}
	if setUp {
		if _, has := name.Properties["up"]; !has {
			return state
		}
	}
	merged := make(map[string]string, len(name.Properties))
	for k, v := range name.Properties {
		merged[k] = v
	}
	if setUp {
		merged["up"] = formatBoolProp(up)
	}
	merged["west"] = formatBoolProp(west)
	merged["east"] = formatBoolProp(east)
	merged["north"] = formatBoolProp(north)
	merged["south"] = formatBoolProp(south)
	if resolved, ok := nameToStateID(name.Name, merged); ok {
		return resolved
	}
	return state
}

func formatBoolProp(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// placeFallenTree is FallenTreeFeature.placeFallenTree: placeStump (with
// stumpDecorators), then sample direction, logLength-2, and start offset 2+nextInt(2),
// walk startPos from origin.Y+1 down at most 6 steps until mayPlaceOn, check
// canPlaceEntireFallenLog, and if valid place the horizontal log blocks into a HashSet
// and run logDecorators.
func (r *decorationRegion) placeFallenTree(set *worldgen.FeatureSet, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.FallenTreeFeatureConfig) error {
	tags := getTreeFeatureCache(set)
	trunkProv, err := tags.getCompiledStateProvider(config.TrunkProvider)
	if err != nil {
		return err
	}
	stumpState, err := r.sampleCompiledStateProvider(set, trunkProv, random, origin)
	if err != nil {
		return err
	}
	r.setBlock(origin.X, origin.Y, origin.Z, stumpState)
	r.markAboveForPostProcessing(origin.X, origin.Y, origin.Z)
	tp := acquireTreePlacer(r, set, random, worldgen.TreeFeatureConfig{})
	tp.isFallenTree = true
	tp.placements = append(tp.placements, treePlacement{x: origin.X, y: origin.Y, z: origin.Z, isLog: true})
	defer func() {
		tp.settleLeavesAndUpdateEdge()
		releaseTreePlacer(tp)
	}()
	if len(config.StumpDecorators) > 0 {
		stumpLogs := [1]treePlacement{{x: origin.X, y: origin.Y, z: origin.Z, isLog: true}}
		dec := treeDecoration{
			t:    tp,
			logs: stumpLogs[:],
		}
		if err := dec.runDecorators(set, config.StumpDecorators); err != nil {
			return err
		}
	}
	direction := darkOakDirections[int(random.NextIntN(4))]
	logLength := config.LogLength.Sample(random) - 2
	dist := 2 + int(random.NextIntN(2))
	startX := origin.X + direction[0]*dist
	startY := origin.Y + 1
	startZ := origin.Z + direction[1]*dist
	for i := 0; i < 6; i++ {
		if r.fallenTreeValidPosFast(tags, startX, startY, startZ) && isFaceSturdy(r.getBlock(startX, startY-1, startZ)) {
			break
		}
		startY--
	}
	gap := 0
	for i := 0; i < logLength; i++ {
		px := startX + direction[0]*i
		py := startY
		pz := startZ + direction[1]*i
		if !r.fallenTreeValidPosFast(tags, px, py, pz) {
			return nil
		}
		if !isFaceSturdy(r.getBlock(px, py-1, pz)) {
			gap++
			if gap > 2 {
				return nil
			}
		} else {
			gap = 0
		}
	}
	axis := "z"
	if direction[0] != 0 {
		axis = "x"
	}
	var rawBuf [16][3]int
	rawLogs := rawBuf[:0]
	for i := 0; i < logLength; i++ {
		px := startX + direction[0]*i
		py := startY
		pz := startZ + direction[1]*i
		state, err := r.sampleCompiledStateProvider(set, trunkProv, random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
		if err != nil {
			return err
		}
		state = stateWithAxisFast(state, axis)
		r.setBlock(px, py, pz, state)
		r.markAboveForPostProcessing(px, py, pz)
		rawLogs = append(rawLogs, [3]int{px, py, pz})
		tp.placements = append(tp.placements, treePlacement{x: px, y: py, z: pz, isLog: true})
	}
	if len(config.LogDecorators) > 0 {
		var ordBuf [16][3]int
		ordered := exactJavaHashSetOrderInto(rawLogs, ordBuf[:0])
		var logBuf [16]treePlacement
		logs := logBuf[:0]
		for _, p := range ordered {
			logs = append(logs, treePlacement{x: p[0], y: p[1], z: p[2], isLog: true})
		}
		dec := treeDecoration{
			t:    tp,
			logs: logs,
		}
		if err := dec.runDecorators(set, config.LogDecorators); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) fallenTreeValidPos(set *worldgen.FeatureSet, x, y, z int) bool {
	return r.fallenTreeValidPosFast(getTreeFeatureCache(set), x, y, z)
}

func (r *decorationRegion) fallenTreeValidPosFast(tags *treeFeatureCache, x, y, z int) bool {
	id := r.getBlock(x, y, z)
	if isAirState(id) {
		return true
	}
	return int(id) < totalBlockStates && tags.tagFlags[id]&(tfLeaf|tfReplaceableByTrees) != 0
}

// notReplayedSums counts configured types that a replayed selector chose and this
// build does not place. It is guarded because region generation runs chunks
// concurrently, and read by the parity diagnostics so the number is printed rather
// than inferred from an absence.
var notReplayedSums = struct {
	mu     sync.Mutex
	counts map[string]int
}{counts: map[string]int{}}

func noteNotReplayed(kind string) {
	notReplayedSums.mu.Lock()
	defer notReplayedSums.mu.Unlock()
	notReplayedSums.counts[kind]++
}

// NotReplayed reports how often each configured type was chosen by a replayed
// selector and then not placed.
func NotReplayed() map[string]int {
	notReplayedSums.mu.Lock()
	defer notReplayedSums.mu.Unlock()
	out := make(map[string]int, len(notReplayedSums.counts))
	for k, v := range notReplayedSums.counts {
		out[k] = v
	}
	return out
}

// ResetNotReplayed clears the counters, so a diagnostic can attribute a number to the
// generation run that produced it.
func ResetNotReplayed() {
	notReplayedSums.mu.Lock()
	defer notReplayedSums.mu.Unlock()
	notReplayedSums.counts = map[string]int{}
}
