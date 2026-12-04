package world

import (
	"fmt"
	"slices"
	"sync"

	"regionio/internal/worldgen"
)

// Tree decorators: the pass that runs after the trunk and canopy are written, over
// the positions the tree itself recorded.
//
// Two things about TreeDecorator.Context are load-bearing here. The logs, leaves and
// roots lists are not in write order: the constructor copies three sets into
// ObjectArrayLists and sorts each by y with a comparator that has no tie-break, so
// the observable order is write order restricted to equal-y groups - which is exactly
// what a stable sort reproduces. BeehiveDecorator then reads getFirst() and getLast()
// of the sorted list, so an unordered bucket would pick a different branch height.
//
// The other is that a decorator writes through decorationSetter, which is a different
// consumer from the ones that filled the lists. A beehive is therefore not a log, and
// podzol from alter_ground is not either: nothing a decorator writes can influence a
// later decorator.

// treeDecoration is the context a decorator sees.
type treeDecoration struct {
	t           *treePlacer
	logs        []treePlacement
	leaves      []treePlacement
	roots       []treePlacement
	lazy        bool
	logsReady   bool
	leavesReady bool
	rootsReady  bool
	scratch     *treeDecScratch
}

type treeDecScratch struct {
	logs      []treePlacement
	leaves    []treePlacement
	roots     []treePlacement
	tmp       []treePlacement
	rawPos    [][3]int
	ordPos    [][3]int
	blacklist map[[3]int]bool
}

var treeDecScratchPool = sync.Pool{
	New: func() any {
		return &treeDecScratch{
			logs:   make([]treePlacement, 0, 64),
			leaves: make([]treePlacement, 0, 256),
			roots:  make([]treePlacement, 0, 32),
			tmp:    make([]treePlacement, 0, 256),
			rawPos: make([][3]int, 0, 256),
			ordPos: make([][3]int, 0, 256),
		}
	},
}

func releaseTreeDecScratch(sc *treeDecScratch) {
	if cap(sc.logs) > 2048 {
		sc.logs = make([]treePlacement, 0, 64)
	} else {
		sc.logs = sc.logs[:0]
	}
	if cap(sc.leaves) > 4096 {
		sc.leaves = make([]treePlacement, 0, 256)
	} else {
		sc.leaves = sc.leaves[:0]
	}
	if cap(sc.roots) > 1024 {
		sc.roots = make([]treePlacement, 0, 32)
	} else {
		sc.roots = sc.roots[:0]
	}
	if cap(sc.tmp) > 4096 {
		sc.tmp = make([]treePlacement, 0, 256)
	} else {
		sc.tmp = sc.tmp[:0]
	}
	if cap(sc.rawPos) > 4096 {
		sc.rawPos = make([][3]int, 0, 256)
	} else {
		sc.rawPos = sc.rawPos[:0]
	}
	if cap(sc.ordPos) > 4096 {
		sc.ordPos = make([][3]int, 0, 256)
	} else {
		sc.ordPos = sc.ordPos[:0]
	}
	if len(sc.blacklist) > 2048 {
		sc.blacklist = nil
	} else if sc.blacklist != nil {
		clear(sc.blacklist)
	}
	treeDecScratchPool.Put(sc)
}

func cmpPlacementY(a, b treePlacement) int {
	if a.y < b.y {
		return -1
	}
	if a.y > b.y {
		return 1
	}
	return 0
}

func buildOrderedPlacementBucket(placements []treePlacement, wantLog, wantRoot bool, dst []treePlacement, rawBuf, ordBuf [][3]int) ([]treePlacement, [][3]int, [][3]int) {
	raw := rawBuf[:0]
	for _, p := range placements {
		if wantRoot {
			if !p.isRoot {
				continue
			}
		} else if wantLog {
			if p.isRoot || !p.isLog {
				continue
			}
		} else {
			if p.isRoot || p.isLog {
				continue
			}
		}
		raw = append(raw, [3]int{p.x, p.y, p.z})
	}
	out := dst[:0]
	if len(raw) == 0 {
		return out, raw, ordBuf
	}
	ord := exactJavaHashSetOrderInto(raw, ordBuf[:0])
	if cap(out) < len(ord) {
		out = make([]treePlacement, 0, len(ord))
	}
	for _, k := range ord {
		out = append(out, treePlacement{x: k[0], y: k[1], z: k[2], isLog: wantLog, isRoot: wantRoot})
	}
	if len(out) > 1 {
		slices.SortStableFunc(out, cmpPlacementY)
	}
	return out, raw, ord
}

// newTreeDecoration buckets what the tree wrote into the HashSet order
// TreeFeature.place's Sets.newHashSet() produces, then orders each bucket by y with a
// stable sort matching TreeDecorator.Context's ObjectArrayList.sort(comparingInt(getY)).
func newTreeDecoration(t *treePlacer) *treeDecoration {
	d := &treeDecoration{t: t}
	sc := treeDecScratchPool.Get().(*treeDecScratch)
	defer releaseTreeDecScratch(sc)
	var logs, leaves, roots []treePlacement
	logs, sc.rawPos, sc.ordPos = buildOrderedPlacementBucket(t.placements, true, false, nil, sc.rawPos, sc.ordPos)
	leaves, sc.rawPos, sc.ordPos = buildOrderedPlacementBucket(t.placements, false, false, nil, sc.rawPos, sc.ordPos)
	roots, sc.rawPos, sc.ordPos = buildOrderedPlacementBucket(t.placements, false, true, nil, sc.rawPos, sc.ordPos)
	d.logs = logs
	d.leaves = leaves
	d.roots = roots
	return d
}

func (d *treeDecoration) hasLogs() bool {
	if !d.lazy || d.logsReady {
		return len(d.logs) > 0
	}
	for _, p := range d.t.placements {
		if !p.isRoot && p.isLog {
			return true
		}
	}
	return false
}

func (d *treeDecoration) getLogs() []treePlacement {
	if !d.lazy || d.logsReady {
		return d.logs
	}
	d.logsReady = true
	if d.scratch != nil {
		d.logs, d.scratch.rawPos, d.scratch.ordPos = buildOrderedPlacementBucket(d.t.placements, true, false, d.scratch.logs, d.scratch.rawPos, d.scratch.ordPos)
		d.scratch.logs = d.logs
	} else {
		d.logs, _, _ = buildOrderedPlacementBucket(d.t.placements, true, false, nil, nil, nil)
	}
	return d.logs
}

func (d *treeDecoration) getLeaves() []treePlacement {
	if !d.lazy || d.leavesReady {
		return d.leaves
	}
	d.leavesReady = true
	if d.scratch != nil {
		d.leaves, d.scratch.rawPos, d.scratch.ordPos = buildOrderedPlacementBucket(d.t.placements, false, false, d.scratch.leaves, d.scratch.rawPos, d.scratch.ordPos)
		d.scratch.leaves = d.leaves
	} else {
		d.leaves, _, _ = buildOrderedPlacementBucket(d.t.placements, false, false, nil, nil, nil)
	}
	return d.leaves
}

func (d *treeDecoration) getRoots() []treePlacement {
	if !d.lazy || d.rootsReady {
		return d.roots
	}
	d.rootsReady = true
	if d.scratch != nil {
		d.roots, d.scratch.rawPos, d.scratch.ordPos = buildOrderedPlacementBucket(d.t.placements, false, true, d.scratch.roots, d.scratch.rawPos, d.scratch.ordPos)
		d.scratch.roots = d.roots
	} else {
		d.roots, _, _ = buildOrderedPlacementBucket(d.t.placements, false, true, nil, nil, nil)
	}
	return d.roots
}

// placeDecorators runs every decorator of the configured tree, in list order, against
// what the tree recorded. It answers an un-modelled decorator with an error rather than
// passing over it - a caller has to be able to tell "nothing wanted this" from "this
// build cannot do this" - and it is placeTree that decides the error is survivable.
func (t *treePlacer) placeDecorators(set *worldgen.FeatureSet) error {
	if len(t.config.Decorators) == 0 {
		return nil
	}
	sc := treeDecScratchPool.Get().(*treeDecScratch)
	defer releaseTreeDecScratch(sc)
	d := treeDecoration{
		t:       t,
		lazy:    true,
		scratch: sc,
	}
	return d.runDecorators(set, t.config.Decorators)
}

func (d *treeDecoration) setDecorationBlock(x, y, z int, state uint16) bool {
	d.t.decorations = append(d.t.decorations, pos3{x, y, z})
	return d.t.r.setBlock(x, y, z, state)
}

func (d *treeDecoration) runDecorators(set *worldgen.FeatureSet, decorators []worldgen.TreeDecorator) error {
	tags := d.t.ensureTags()
	for _, decorator := range decorators {
		switch decorator.Type {
		case "minecraft:beehive":
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: beehive decorator has no readable probability")
			}
			if len(decorator.Fields) != 1 {
				return fmt.Errorf("world: beehive decorator carries %d fields, and only probability is modelled for it", len(decorator.Fields))
			}
			if err := d.placeBeehive(float32(probability)); err != nil {
				return err
			}
		case "minecraft:alter_ground":
			raw, ok := decorator.Provider("provider")
			if !ok {
				return fmt.Errorf("world: alter_ground decorator has no provider")
			}
			if len(decorator.Fields) != 1 {
				return fmt.Errorf("world: alter_ground decorator carries %d fields, and only provider is modelled for it", len(decorator.Fields))
			}
			prov, err := tags.getCompiledStateProvider(raw)
			if err != nil {
				return fmt.Errorf("world: alter_ground provider is unreadable: %w", err)
			}
			if err := d.alterGround(set, prov); err != nil {
				return err
			}
		case "minecraft:place_on_ground":
			raw, ok := decorator.Provider("block_state_provider")
			if !ok {
				return fmt.Errorf("world: place_on_ground decorator has no block_state_provider")
			}
			tries := 128
			if v, ok := decorator.Scalar("tries"); ok {
				tries = v
			}
			radius := 2
			if v, ok := decorator.Scalar("radius"); ok {
				radius = v
			}
			height := 1
			if v, ok := decorator.Scalar("height"); ok {
				height = v
			}
			for key := range decorator.Fields {
				switch key {
				case "block_state_provider", "tries", "radius", "height":
				default:
					return fmt.Errorf("world: place_on_ground decorator carries unmodelled field %q", key)
				}
			}
			prov, err := tags.getCompiledStateProvider(raw)
			if err != nil {
				return fmt.Errorf("world: place_on_ground provider is unreadable: %w", err)
			}
			if err := d.placeOnGround(set, prov, tries, radius, height); err != nil {
				return err
			}
		case "minecraft:trunk_vine":
			if len(decorator.Fields) != 0 {
				return fmt.Errorf("world: trunk_vine decorator carries %d fields, want 0", len(decorator.Fields))
			}
			if err := d.placeTrunkVine(); err != nil {
				return err
			}
		case "minecraft:leave_vine":
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: leave_vine decorator has no readable probability")
			}
			if len(decorator.Fields) != 1 {
				return fmt.Errorf("world: leave_vine decorator carries %d fields, want 1", len(decorator.Fields))
			}
			if err := d.placeLeaveVine(float32(probability)); err != nil {
				return err
			}
		case "minecraft:cocoa":
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: cocoa decorator has no readable probability")
			}
			if len(decorator.Fields) != 1 {
				return fmt.Errorf("world: cocoa decorator carries %d fields, want 1", len(decorator.Fields))
			}
			if err := d.placeCocoa(float32(probability)); err != nil {
				return err
			}
		case "minecraft:attached_to_logs":
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: attached_to_logs decorator has no readable probability")
			}
			rawProvider, ok := decorator.Provider("block_provider")
			if !ok {
				return fmt.Errorf("world: attached_to_logs decorator has no block_provider")
			}
			dirs, ok := decorator.Directions("directions")
			if !ok {
				return fmt.Errorf("world: attached_to_logs decorator has no directions")
			}
			if len(decorator.Fields) != 3 {
				return fmt.Errorf("world: attached_to_logs decorator carries %d fields, want 3", len(decorator.Fields))
			}
			prov, err := tags.getCompiledStateProvider(rawProvider)
			if err != nil {
				return fmt.Errorf("world: attached_to_logs provider is unreadable: %w", err)
			}
			if err := d.placeAttachedToLogs(set, prov, float32(probability), dirs); err != nil {
				return err
			}
		case "minecraft:attached_to_leaves":
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no readable probability")
			}
			exclXZ, ok := decorator.Scalar("exclusion_radius_xz")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no exclusion_radius_xz")
			}
			exclY, ok := decorator.Scalar("exclusion_radius_y")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no exclusion_radius_y")
			}
			rawProvider, ok := decorator.Provider("block_provider")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no block_provider")
			}
			reqEmpty, ok := decorator.Scalar("required_empty_blocks")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no required_empty_blocks")
			}
			dirs, ok := decorator.Directions("directions")
			if !ok {
				return fmt.Errorf("world: attached_to_leaves decorator has no directions")
			}
			prov, err := tags.getCompiledStateProvider(rawProvider)
			if err != nil {
				return fmt.Errorf("world: attached_to_leaves provider is unreadable: %w", err)
			}
			if err := d.placeAttachedToLeaves(set, prov, float32(probability), exclXZ, exclY, reqEmpty, dirs); err != nil {
				return err
			}
		case "minecraft:creaking_heart":
			if len(decorator.Fields) != 1 {
				return &unmodelledPart{kind: "tree_decorator", name: decorator.Type}
			}
			probability, ok := decorator.Float("probability")
			if !ok {
				return fmt.Errorf("world: creaking_heart decorator has no readable probability")
			}
			if err := d.placeCreakingHeart(float32(probability)); err != nil {
				return err
			}
		case "minecraft:pale_moss":
			if len(decorator.Fields) == 0 {
				return &unmodelledPart{kind: "tree_decorator", name: decorator.Type}
			}
			leavesProb, ok := decorator.Float("leaves_probability")
			if !ok {
				return fmt.Errorf("world: pale_moss decorator has no leaves_probability")
			}
			trunkProb, ok := decorator.Float("trunk_probability")
			if !ok {
				return fmt.Errorf("world: pale_moss decorator has no trunk_probability")
			}
			groundProb, ok := decorator.Float("ground_probability")
			if !ok {
				return fmt.Errorf("world: pale_moss decorator has no ground_probability")
			}
			if err := d.placePaleMoss(set, float32(leavesProb), float32(trunkProb), float32(groundProb)); err != nil {
				return err
			}
		default:
			return &unmodelledPart{kind: "tree_decorator", name: decorator.Type}
		}
	}
	return nil
}

// getLowestTrunkOrRootOfTree is TreeFeature's static helper: with no roots it answers
// with the whole log list; if the first root shares the first log's y it prepends the
// logs to the roots; otherwise it answers with the roots.
func (d *treeDecoration) lowestTrunk() []treePlacement {
	roots := d.getRoots()
	if len(roots) == 0 {
		return d.getLogs()
	}
	logs := d.getLogs()
	if len(logs) > 0 && roots[0].y == logs[0].y {
		out := make([]treePlacement, 0, len(logs)+len(roots))
		out = append(out, logs...)
		out = append(out, roots...)
		return out
	}
	return roots
}

var beehiveSteps = [3][2]int{{1, 0}, {0, 1}, {-1, 0}}

// placeBeehive is BeehiveDecorator.place: one float draw against the configured
// probability, a branch height taken from the recorded leaves and logs, the three
// horizontal neighbours of every log on that height as candidates, a shuffle, then the
// first candidate with air in front of it.
func (d *treeDecoration) placeBeehive(probability float32) error {
	if !d.hasLogs() {
		return nil
	}
	random := d.t.random
	if random.NextFloat() >= probability {
		return nil
	}
	logs := d.getLogs()
	leaves := d.getLeaves()
	height := 0
	if len(leaves) > 0 {
		// max(first leaf y - 1, first log y + 1)
		height = maxInt(leaves[0].y-1, logs[0].y+1)
	} else {
		// min(first log y + 1 + nextInt(3), last log y) - and the draw happens only
		// on this branch.
		height = minInt(logs[0].y+1+int(random.NextIntN(3)), logs[len(logs)-1].y)
	}
	var candBuf [16]treePlacement
	candidates := candBuf[:0]
	// SPAWN_DIRECTIONS is Direction.Plane.HORIZONTAL ({NORTH, EAST, SOUTH, WEST})
	// filtered to exclude WORLDGEN_FACING.getOpposite() (NORTH): {EAST, SOUTH, WEST}.
	for _, log := range logs {
		if log.y != height {
			continue
		}
		for _, step := range beehiveSteps {
			candidates = append(candidates, treePlacement{x: log.x + step[0], y: log.y, z: log.z + step[1]})
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	shufflePositions(candidates, random)
	initTreeStaticTables()
	for _, c := range candidates {
		if !d.isAir(c.x, c.y, c.z) || !d.isAir(c.x, c.y, c.z+1) {
			continue
		}
		if !treeStateBeeNestOK {
			return fmt.Errorf("world: minecraft:bee_nest is not a known block state")
		}
		if !d.setDecorationBlock(c.x, c.y, c.z, treeStateBeeNestSouth) {
			return nil
		}
		// lambda$place$3: 2 + nextInt(2) bees, each created via BeehiveBlockEntity.Occupant.create(random.nextInt(599))
		// with entity_data={id:"minecraft:bee"}, ticks_in_hive=0..598, min_ticks_in_hive=600.
		beeCount := 2 + int(random.NextIntN(2))
		bees := make([]BeehiveOccupant, beeCount)
		for i := 0; i < beeCount; i++ {
			bees[i] = BeehiveOccupant{
				EntityID:       "minecraft:bee",
				TicksInHive:    int(random.NextIntN(599)),
				MinTicksInHive: 600,
			}
		}
		d.t.r.addStructureBlockEntity(StructureBlockEntity{
			ID:   "minecraft:beehive",
			X:    c.x,
			Y:    c.y,
			Z:    c.z,
			Bees: bees,
		})
		return nil
	}
	return nil
}

var alterGroundCorners = [4][2]int{{-1, -1}, {2, -1}, {-1, 2}, {2, 2}}

// alterGround is AlterGroundDecorator.place: a ring of ground-painting around every
// lowest-trunk cell, plus five sampled offsets, then a downward search for the first
// cell the provider has an opinion about.
func (d *treeDecoration) alterGround(set *worldgen.FeatureSet, prov *compiledStateProvider) error {
	lowest := d.lowestTrunk()
	if len(lowest) == 0 {
		return nil
	}
	base := lowest[0].y
	random := d.t.random
	for _, p := range lowest {
		if p.y != base {
			continue
		}
		// Four fixed circles, then five sampled ones kept on the ring of the 8x8 grid.
		for _, corner := range alterGroundCorners {
			if err := d.paintCircleCompiled(set, prov, p.x+corner[0], p.y, p.z+corner[1]); err != nil {
				return err
			}
		}
		for i := 0; i < 5; i++ {
			draw := int(random.NextIntN(64))
			k, l := draw%8, draw/8
			if k != 0 && k != 7 && l != 0 && l != 7 {
				continue
			}
			if err := d.paintCircleCompiled(set, prov, p.x+k-3, p.y, p.z+l-3); err != nil {
				return err
			}
		}
	}
	return nil
}

// paintCircle is placeCircle: the 5x5 without its four exact corners.
func (d *treeDecoration) paintCircle(set *worldgen.FeatureSet, spec worldgen.StateProviderSpec, x, y, z int) error {
	prov := d.t.ensureTags().compileStateProviderSpec(spec)
	return d.paintCircleCompiled(set, prov, x, y, z)
}

func (d *treeDecoration) paintCircleCompiled(set *worldgen.FeatureSet, prov *compiledStateProvider, x, y, z int) error {
	for dx := -2; dx <= 2; dx++ {
		for dz := -2; dz <= 2; dz++ {
			if abs(dx) == 2 && abs(dz) == 2 {
				continue
			}
			if err := d.paintGround(set, prov, x+dx, y, z+dz); err != nil {
				return err
			}
		}
	}
	return nil
}

// paintGround is placeBlockAt: from two above the trunk base down to three below, the
// first cell whose provider has an answer gets it. A cell that answers nothing stops
// the search only once it is below the trunk base; above the base, air is skipped over
// so the podzol lands under the leaves rather than on the surface.
func (d *treeDecoration) paintGround(set *worldgen.FeatureSet, prov *compiledStateProvider, x, y, z int) error {
	for offset := 2; offset >= -3; offset-- {
		position := worldgen.FeaturePosition{X: x, Y: y + offset, Z: z}
		state, ok, err := d.t.r.sampleOptionalCompiledStateProvider(set, prov, d.t.random, position)
		if err != nil {
			return err
		}
		if ok {
			d.setDecorationBlock(x, y+offset, z, state)
			return nil
		}
		if !d.isAir(x, y+offset, z) && offset < 0 {
			return nil
		}
	}
	return nil
}

// placeOnGround is PlaceOnGroundDecorator.place: a bounding box around the lowest-y
// trunk cells inflated by (radius, height, radius), then `tries` sampled positions each
// tested with attemptToPlaceBlockAbove before the provider is drawn.
func (d *treeDecoration) placeOnGround(set *worldgen.FeatureSet, prov *compiledStateProvider, tries, radius, height int) error {
	lowest := d.lowestTrunk()
	if len(lowest) == 0 {
		return nil
	}
	baseY := lowest[0].y
	minX, maxX := lowest[0].x, lowest[0].x
	minZ, maxZ := lowest[0].z, lowest[0].z
	for _, p := range lowest {
		if p.y == baseY {
			minX = minInt(minX, p.x)
			maxX = maxInt(maxX, p.x)
			minZ = minInt(minZ, p.z)
			maxZ = maxInt(maxZ, p.z)
		}
	}
	random := d.t.random
	boxMinX, boxMaxX := minX-radius, maxX+radius
	boxMinY, boxMaxY := baseY-height, baseY+height
	boxMinZ, boxMaxZ := minZ-radius, maxZ+radius
	spanX := int32(boxMaxX - boxMinX + 1)
	spanY := int32(boxMaxY - boxMinY + 1)
	spanZ := int32(boxMaxZ - boxMinZ + 1)
	r := d.t.r
	for i := 0; i < tries; i++ {
		x := boxMinX + int(random.NextIntN(spanX))
		y := boxMinY + int(random.NextIntN(spanY))
		z := boxMinZ + int(random.NextIntN(spanZ))
		aboveY := y + 1
		above := r.getBlock(x, aboveY, z)
		if !isAirState(above) && !(int(above) < totalBlockStates && treeStaticFlags[above]&treeFlagVine != 0) {
			continue
		}
		if !isFaceSturdy(r.getBlock(x, y, z)) {
			continue
		}
		if r.heightAt("MOTION_BLOCKING_NO_LEAVES", x, z) > aboveY {
			continue
		}
		state, err := r.sampleCompiledStateProvider(set, prov, random, worldgen.FeaturePosition{X: x, Y: aboveY, Z: z})
		if err != nil {
			return err
		}
		d.setDecorationBlock(x, aboveY, z, state)
	}
	return nil
}

// placeTrunkVine is TrunkVineDecorator.place: four nextInt(3) rolls per log in west,
// east, north, south order, placing a vine attached to the log face when the roll is >0
// and the neighbour is air.
func (d *treeDecoration) placeTrunkVine() error {
	initTreeStaticTables()
	if !treeStateVineOK {
		return fmt.Errorf("world: minecraft:vine is not a known block state")
	}
	random := d.t.random
	for _, p := range d.getLogs() {
		if random.NextIntN(3) > 0 && d.isAir(p.x-1, p.y, p.z) {
			d.setDecorationBlock(p.x-1, p.y, p.z, treeStateVineEast)
		}
		if random.NextIntN(3) > 0 && d.isAir(p.x+1, p.y, p.z) {
			d.setDecorationBlock(p.x+1, p.y, p.z, treeStateVineWest)
		}
		if random.NextIntN(3) > 0 && d.isAir(p.x, p.y, p.z-1) {
			d.setDecorationBlock(p.x, p.y, p.z-1, treeStateVineSouth)
		}
		if random.NextIntN(3) > 0 && d.isAir(p.x, p.y, p.z+1) {
			d.setDecorationBlock(p.x, p.y, p.z+1, treeStateVineNorth)
		}
	}
	return nil
}

func (d *treeDecoration) placeVine(x, y, z int, face string) error {
	initTreeStaticTables()
	if !treeStateVineOK {
		return fmt.Errorf("world: minecraft:vine is not a known block state")
	}
	var state uint16
	switch face {
	case "east":
		state = treeStateVineEast
	case "west":
		state = treeStateVineWest
	case "north":
		state = treeStateVineNorth
	case "south":
		state = treeStateVineSouth
	default:
		props := map[string]string{
			"east":  "false",
			"north": "false",
			"south": "false",
			"up":    "false",
			"west":  "false",
		}
		props[face] = "true"
		var ok bool
		state, ok = nameToStateID("minecraft:vine", props)
		if !ok {
			return fmt.Errorf("world: minecraft:vine is not a known block state")
		}
	}
	d.setDecorationBlock(x, y, z, state)
	return nil
}

// placeAttachedToLogs is AttachedToLogsDecorator.place: Util.shuffledCopy over the
// sorted logs list, then per log one Util.getRandom direction pick and one nextFloat
// <= probability gate before checking air and sampling the block provider.
func (d *treeDecoration) placeAttachedToLogs(set *worldgen.FeatureSet, prov *compiledStateProvider, probability float32, dirs []string) error {
	random := d.t.random
	var stepBuf [6][3]int
	steps := stepBuf[:0]
	for _, dir := range dirs {
		switch dir {
		case "down":
			steps = append(steps, [3]int{0, -1, 0})
		case "up":
			steps = append(steps, [3]int{0, 1, 0})
		case "north":
			steps = append(steps, [3]int{0, 0, -1})
		case "south":
			steps = append(steps, [3]int{0, 0, 1})
		case "west":
			steps = append(steps, [3]int{-1, 0, 0})
		case "east":
			steps = append(steps, [3]int{1, 0, 0})
		default:
			return fmt.Errorf("world: attached_to_logs has unknown direction %q", dir)
		}
	}
	srcLogs := d.getLogs()
	var logs []treePlacement
	if d.scratch != nil {
		logs = append(d.scratch.tmp[:0], srcLogs...)
		d.scratch.tmp = logs
	} else {
		logs = make([]treePlacement, len(srcLogs))
		copy(logs, srcLogs)
	}
	shufflePositions(logs, random)
	nSteps := int32(len(steps))
	for _, p := range logs {
		step := steps[int(random.NextIntN(nSteps))]
		tx, ty, tz := p.x+step[0], p.y+step[1], p.z+step[2]
		if random.NextFloat() <= probability && d.isAir(tx, ty, tz) {
			state, err := d.t.r.sampleCompiledStateProvider(set, prov, random, worldgen.FeaturePosition{X: tx, Y: ty, Z: tz})
			if err != nil {
				return err
			}
			d.setDecorationBlock(tx, ty, tz, state)
		}
	}
	return nil
}

// placeLeaveVine is LeaveVineDecorator.place: four nextFloat() < probability rolls per
// leaf in west, east, north, south order, placing a hanging vine up to 5 blocks long.
func (d *treeDecoration) placeLeaveVine(probability float32) error {
	initTreeStaticTables()
	if !treeStateVineOK {
		return fmt.Errorf("world: minecraft:vine is not a known block state")
	}
	random := d.t.random
	for _, p := range d.getLeaves() {
		if random.NextFloat() < probability && d.isAir(p.x-1, p.y, p.z) {
			d.addHangingVineState(p.x-1, p.y, p.z, treeStateVineEast)
		}
		if random.NextFloat() < probability && d.isAir(p.x+1, p.y, p.z) {
			d.addHangingVineState(p.x+1, p.y, p.z, treeStateVineWest)
		}
		if random.NextFloat() < probability && d.isAir(p.x, p.y, p.z-1) {
			d.addHangingVineState(p.x, p.y, p.z-1, treeStateVineSouth)
		}
		if random.NextFloat() < probability && d.isAir(p.x, p.y, p.z+1) {
			d.addHangingVineState(p.x, p.y, p.z+1, treeStateVineNorth)
		}
	}
	return nil
}

func (d *treeDecoration) addHangingVineState(x, y, z int, state uint16) {
	d.setDecorationBlock(x, y, z, state)
	for rem, cy := 4, y-1; d.isAir(x, cy, z) && rem > 0; rem, cy = rem-1, cy-1 {
		d.setDecorationBlock(x, cy, z, state)
	}
}

var cocoaHorizDirs = [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}

// placeCocoa is CocoaDecorator.place: one nextFloat() >= probability gate, then for
// every log within 2 vertical blocks of the lowest log, four horizontal directions in
// NORTH, EAST, SOUTH, WEST order with nextFloat() <= 0.25 placing cocoa on the opposite
// face facing back toward the log.
func (d *treeDecoration) placeCocoa(probability float32) error {
	random := d.t.random
	if random.NextFloat() >= probability || !d.hasLogs() {
		return nil
	}
	initTreeStaticTables()
	if !treeStateCocoaOK {
		return fmt.Errorf("world: minecraft:cocoa is not a known block state")
	}
	logs := d.getLogs()
	treeY := logs[0].y
	for _, p := range logs {
		if p.y-treeY > 2 {
			continue
		}
		for di, dir := range cocoaHorizDirs {
			if random.NextFloat() <= 0.25 {
				cx, cy, cz := p.x-dir[0], p.y, p.z-dir[1]
				if d.isAir(cx, cy, cz) {
					age := int(random.NextIntN(3))
					d.setDecorationBlock(cx, cy, cz, treeStateCocoa[di][age])
				}
			}
		}
	}
	return nil
}

// placeAttachedToLeaves is AttachedToLeavesDecorator.place: Util.shuffledCopy over the
// sorted leaves list, then per leaf one direction pick, a blacklist check, a probability
// roll and requiredEmptyBlocks air check, sampling the provider and inflating the
// blacklist around the placed position.
func (d *treeDecoration) placeAttachedToLeaves(set *worldgen.FeatureSet, prov *compiledStateProvider, probability float32, exclXZ, exclY, requiredEmptyBlocks int, dirs []string) error {
	random := d.t.random
	var stepBuf [6][3]int
	steps := stepBuf[:0]
	for _, dir := range dirs {
		switch dir {
		case "down":
			steps = append(steps, [3]int{0, -1, 0})
		case "up":
			steps = append(steps, [3]int{0, 1, 0})
		case "north":
			steps = append(steps, [3]int{0, 0, -1})
		case "south":
			steps = append(steps, [3]int{0, 0, 1})
		case "west":
			steps = append(steps, [3]int{-1, 0, 0})
		case "east":
			steps = append(steps, [3]int{1, 0, 0})
		default:
			return fmt.Errorf("world: attached_to_leaves has unknown direction %q", dir)
		}
	}
	var blacklist map[[3]int]bool
	if d.scratch != nil {
		if d.scratch.blacklist == nil {
			d.scratch.blacklist = make(map[[3]int]bool, 64)
		} else {
			clear(d.scratch.blacklist)
		}
		blacklist = d.scratch.blacklist
	} else {
		blacklist = make(map[[3]int]bool, 64)
	}
	srcLeaves := d.getLeaves()
	var leaves []treePlacement
	if d.scratch != nil {
		leaves = append(d.scratch.tmp[:0], srcLeaves...)
		d.scratch.tmp = leaves
	} else {
		leaves = make([]treePlacement, len(srcLeaves))
		copy(leaves, srcLeaves)
	}
	shufflePositions(leaves, random)
	nSteps := int32(len(steps))
	for _, leaf := range leaves {
		dir := steps[int(random.NextIntN(nSteps))]
		px, py, pz := leaf.x+dir[0], leaf.y+dir[1], leaf.z+dir[2]
		if blacklist[[3]int{px, py, pz}] {
			continue
		}
		if random.NextFloat() < probability && d.hasRequiredEmptyBlocks(leaf, dir, requiredEmptyBlocks) {
			state, err := d.t.r.sampleCompiledStateProvider(set, prov, random, worldgen.FeaturePosition{X: px, Y: py, Z: pz})
			if err != nil {
				return err
			}
			d.setDecorationBlock(px, py, pz, state)
			for dy := -exclY; dy <= exclY; dy++ {
				for dz := -exclXZ; dz <= exclXZ; dz++ {
					for dx := -exclXZ; dx <= exclXZ; dx++ {
						blacklist[[3]int{px + dx, py + dy, pz + dz}] = true
					}
				}
			}
		}
	}
	return nil
}

func (d *treeDecoration) hasRequiredEmptyBlocks(leaf treePlacement, dir [3]int, requiredEmptyBlocks int) bool {
	for i := 1; i <= requiredEmptyBlocks; i++ {
		if !d.isAir(leaf.x+dir[0]*i, leaf.y+dir[1]*i, leaf.z+dir[2]*i) {
			return false
		}
	}
	return true
}

// placeCreakingHeart is CreakingHeartDecorator.place: if logs is empty, return
// without drawing; otherwise one nextFloat() >= probability gate, Util.shuffledCopy
// over logs, then the first log whose 6 axis neighbours are all #minecraft:logs is
// replaced by a dormant natural creaking_heart.
func (d *treeDecoration) placeCreakingHeart(probability float32) error {
	if !d.hasLogs() {
		return nil
	}
	random := d.t.random
	if random.NextFloat() >= probability {
		return nil
	}
	srcLogs := d.getLogs()
	var heartPlacements []treePlacement
	if d.scratch != nil {
		heartPlacements = append(d.scratch.tmp[:0], srcLogs...)
		d.scratch.tmp = heartPlacements
	} else {
		heartPlacements = make([]treePlacement, len(srcLogs))
		copy(heartPlacements, srcLogs)
	}
	shufflePositions(heartPlacements, random)
	tags := d.t.ensureTags()
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for _, pos := range heartPlacements {
		allLogs := true
		for _, dir := range dirs {
			st := d.t.stateAt(pos.x+dir[0], pos.y+dir[1], pos.z+dir[2])
			if int(st) >= totalBlockStates || tags.tagFlags[st]&tfLog == 0 {
				allLogs = false
				break
			}
		}
		if allLogs {
			if !treeStateCreakingOK {
				return fmt.Errorf("world: minecraft:creaking_heart is not a known block state")
			}
			if d.setDecorationBlock(pos.x, pos.y, pos.z, treeStateCreakingHeart) {
				d.t.r.addStructureBlockEntity(StructureBlockEntity{
					ID: "minecraft:creaking_heart",
					X:  pos.x,
					Y:  pos.y,
					Z:  pos.z,
				})
			}
			return nil
		}
	}
	return nil
}

// placePaleMoss is PaleMossDecorator.place: shuffles logs to pick a lowest-Y origin for
// pale_moss_patch, then hangs pale_hanging_moss chains below logs and leaves.
func (d *treeDecoration) placePaleMoss(set *worldgen.FeatureSet, leavesProb, trunkProb, groundProb float32) error {
	random := d.t.random
	srcLogs := d.getLogs()
	if len(srcLogs) == 0 {
		return nil
	}
	var logs []treePlacement
	if d.scratch != nil {
		logs = append(d.scratch.tmp[:0], srcLogs...)
		d.scratch.tmp = logs
	} else {
		logs = make([]treePlacement, len(srcLogs))
		copy(logs, srcLogs)
	}
	shufflePositions(logs, random)
	origin := logs[0]
	for _, p := range logs[1:] {
		if p.y < origin.y {
			origin = p
		}
	}
	if random.NextFloat() < groundProb {
		patchCfg, err := set.VegetationPatch("minecraft:pale_moss_patch")
		if err != nil {
			return err
		}
		d.t.r.placeVegetationPatch(random, worldgen.FeaturePosition{X: origin.x, Y: origin.y + 1, Z: origin.z}, patchCfg, set, false)
	}
	for _, p := range srcLogs {
		if random.NextFloat() < trunkProb && d.isAir(p.x, p.y-1, p.z) {
			if err := d.addMossHanger(p.x, p.y-1, p.z); err != nil {
				return err
			}
		}
	}
	for _, p := range d.getLeaves() {
		if random.NextFloat() < leavesProb && d.isAir(p.x, p.y-1, p.z) {
			if err := d.addMossHanger(p.x, p.y-1, p.z); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *treeDecoration) addMossHanger(x, y, z int) error {
	initTreeStaticTables()
	if !treeStatePaleHangOK {
		return fmt.Errorf("world: minecraft:pale_hanging_moss is not a known block state")
	}
	random := d.t.random
	cy := y
	for d.isAir(x, cy-1, z) && float64(random.NextFloat()) >= 0.5 {
		d.setDecorationBlock(x, cy, z, treeStatePaleHangBody)
		cy--
	}
	d.setDecorationBlock(x, cy, z, treeStatePaleHangTip)
	return nil
}

// isAir is Context.isAir, which asks the world rather than the recorded placements.
func (d *treeDecoration) isAir(x, y, z int) bool {
	return isAirState(d.t.r.getBlock(x, y, z))
}

// shufflePositions is Util.shuffle: the same Fisher-Yates walk Java performs, from
// the end down, one nextInt per step, so the surviving candidate is decided by the
// same draws it was decided by there.
func shufflePositions(items []treePlacement, random worldgen.RandomSource) {
	for size := len(items); size > 1; size-- {
		pick := int(random.NextIntN(int32(size)))
		items[size-1], items[pick] = items[pick], items[size-1]
	}
}
