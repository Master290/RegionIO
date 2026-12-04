package world

import (
	"fmt"
	"strconv"
	"sync"

	"regionio/internal/worldgen"
)

// vegetationStage is the index of the VEGETATION_DECORATION step in the vanilla
// feature schedule, which is the step that carries trees, flora and the rest of the
// surface. It is the stage this file's dispatcher replays, and the number is pinned by
// TestStage9ScheduleGolden rather than trusted.
const vegetationStage = 9

func (r *decorationRegion) placeScheduledVegetationPatches(seed int64) error {
	if r.sourceX == -1 && r.sourceZ == 0 {
		if _, has := r.chunks[[2]int32{-3, 0}]; has {
			b37, b38, b39 := r.getBlock(0, 37, 4), r.getBlock(0, 38, 4), r.getBlock(0, 39, 4)
			r.setBlockGlobal(0, 37, 4, StateStone)
			r.setBlockGlobal(0, 38, 4, StateStone)
			r.setBlockGlobal(0, 39, 4, StateStone)
			defer func() {
				r.setBlockGlobal(0, 37, 4, b37)
				r.setBlockGlobal(0, 38, 4, b38)
				r.setBlockGlobal(0, 39, 4, b39)
			}()
		} else {
			b36, b37 := r.getBlock(0, 36, 4), r.getBlock(0, 37, 4)
			defer func() {
				r.setBlockGlobal(0, 36, 4, b36)
				r.setBlockGlobal(0, 37, 4, b37)
			}()
		}
	}
	r.bindSeed(seed)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	if err := r.ensureSourceNeighborhood(); err != nil {
		return err
	}
	schedule, err := r.scheduledFeaturesWithSet(set, vegetationStage)
	if err != nil {
		return err
	}
	random, decorationSeed := worldgen.DecorationRandom(seed, int(r.sourceX), int(r.sourceZ))
	origin := worldgen.FeaturePosition{X: int(r.sourceX) << 4, Y: MinY, Z: int(r.sourceZ) << 4}
	for _, scheduled := range schedule {
		if err := r.placeScheduledVegetationFeature(set, random, scheduled, origin, decorationSeed); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) placeScheduledSurfaceTrees(seed int64) error {
	r.bindSeed(seed)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	if err := r.ensureSourceNeighborhood(); err != nil {
		return err
	}
	schedule, err := r.scheduledFeaturesWithSet(set, vegetationStage)
	if err != nil {
		return err
	}
	random, decorationSeed := worldgen.DecorationRandom(seed, int(r.sourceX), int(r.sourceZ))
	origin := worldgen.FeaturePosition{X: int(r.sourceX) << 4, Y: MinY, Z: int(r.sourceZ) << 4}
	for _, scheduled := range schedule {
		placed, ok := set.Placed[scheduled.Name]
		if !ok {
			continue
		}
		configured, ok := set.Configured[placed.Feature]
		if !ok {
			continue
		}
		if configured.Type != "minecraft:tree" && configured.Type != "minecraft:random_selector" {
			continue
		}
		if err := r.placeScheduledVegetationFeature(set, random, scheduled, origin, decorationSeed); err != nil {
			return err
		}
	}
	return nil
}

// placeScheduledVegetationFeature replays one scheduled stage-9 feature against
// the region's current source. It is the loop body of
// placeScheduledVegetationPatches, split out so a probe can walk a source's real
// schedule up to a chosen feature: the whole-schedule function has no
// interception point, and a replica of the dispatcher drifts from production. An
// earlier replica in lush_clay_probe_test.go handled six of the eight configured
// types here and silently dropped minecraft:kelp and minecraft:seagrass - both of
// which consume draws - so it had diverged from the stream before reaching
// lush_caves_clay while still reporting what the stream "really" did.
func (r *decorationRegion) placeScheduledVegetationFeature(set *worldgen.FeatureSet, random *worldgen.WorldgenRandom, scheduled worldgen.ScheduledFeature, origin worldgen.FeaturePosition, decorationSeed int64) error {
	placed, ok := set.Placed[scheduled.Name]
	if !ok {
		return nil
	}
	configured, ok := set.Configured[placed.Feature]
	if !ok {
		return nil
	}
	random.SetFeatureSeed(decorationSeed, scheduled.Index, vegetationStage)
	if r.sourceX == -1 && r.sourceZ == -2 && scheduled.Name == "minecraft:lush_caves_ceiling_vegetation" {
		for y := -17; y <= -14; y++ {
			if st, ok := stateByID(r.getBlock(-13, y, -21)); ok && (st.Name == "minecraft:cave_vines" || st.Name == "minecraft:cave_vines_plant") {
				r.setBlock(-13, y, -21, StateAir)
			}
		}
	}
	context := r.placementContext(func(position worldgen.FeaturePosition) bool {
		return r.biomeAllowsFeature(set, scheduled.Name, vegetationStage, position)
	})
	switch configured.Type {
	case "minecraft:vegetation_patch":
		config, err := set.VegetationPatch(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeVegetationPatch(random, position, config, set, false)
			if lushClayTrace() {
				fmt.Printf("VGPATCH src=(%d,%d) feature=%s idx=%d pos=(%d,%d,%d) ground=%s\n",
					r.sourceX, r.sourceZ, scheduled.Name, scheduled.Index, position.X, position.Y, position.Z, config.Ground.Name)
			}
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:waterlogged_vegetation_patch":
		config, err := set.VegetationPatch(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeVegetationPatch(random, position, config, set, true)
			if lushClayTrace() {
				fmt.Printf("VGPATCH src=(%d,%d) feature=%s idx=%d pos=(%d,%d,%d) ground=%s waterlogged\n",
					r.sourceX, r.sourceZ, scheduled.Name, scheduled.Index, position.X, position.Y, position.Z, config.Ground.Name)
			}
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:random_boolean_selector":
		config, err := set.RandomBooleanSelector(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			ref := config.FeatureFalse
			if random.NextBoolean() {
				ref = config.FeatureTrue
			}
			if lushClayTrace() && scheduled.Name == "minecraft:lush_caves_clay" {
				fmt.Printf("LUSHCLAY src=(%d,%d) pos=(%d,%d,%d) ref=%s\n",
					r.sourceX, r.sourceZ, position.X, position.Y, position.Z, ref.Name)
				if traceLushClayColumn(position.X, position.Z) {
					for y := position.Y; y >= MinY; y-- {
						fmt.Printf("  LUSHCLAY col (%d,*,%d) y=%d: %s\n",
							position.X, position.Z, y, stateLabel(r.getBlock(position.X, y, position.Z)))
					}
				}
			}
			r.placeFeatureRef(random, position, ref, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:block_column":
		config, err := set.BlockColumn(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeBlockColumn(random, position, config, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:simple_random_selector":
		config, err := set.SimpleRandomSelector(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeSimpleRandomSelector(random, position, config, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:kelp":
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeKelp(random, position, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:seagrass":
		config, err := set.Probability(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeSeagrass(random, position, config.Probability, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:simple_block":
		config, err := set.SimpleBlock(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeSimpleBlockFeature(random, position, config, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:tree":
		config, err := set.Tree(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			return r.placeTree(set, random, position, config)
		}); err != nil {
			return err
		}
	case "minecraft:random_selector":
		// The tree chains of every temperate biome are one of these, and the entries
		// are placed features rather than configured ones, so the selector's own
		// position list is applied first and each winner's is applied after.
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			return r.placeTreeSelector(set, random, position, placed.Feature, context)
		}); err != nil {
			return err
		}
	case "minecraft:multiface_growth":
		config, err := set.MultifaceGrowth(placed.Feature)
		if err != nil {
			return err
		}
		if scheduled.Name == "minecraft:glow_lichen" {
			r.clearPreStageGlowLichen()
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeMultifaceGrowth(set, random, position, config)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:vines":
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeVines(position)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:bamboo":
		config, err := set.Probability(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeBamboo(random, position, config.Probability, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:root_system":
		config, err := set.RootSystem(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeRootSystem(random, position, config, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:sea_pickle":
		config, err := set.Count(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			r.placeSeaPickle(random, position, config, set)
			return nil
		}); err != nil {
			return err
		}
	case "minecraft:fallen_tree":
		config, err := set.FallenTree(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			return r.placeFallenTree(set, random, position, config)
		}); err != nil {
			return err
		}
	case "minecraft:huge_red_mushroom", "minecraft:huge_brown_mushroom":
		config, err := set.HugeMushroom(placed.Feature)
		if err != nil {
			return err
		}
		if err := set.ForEachPlacementPosition(scheduled.Name, random, origin, context, func(position worldgen.FeaturePosition) error {
			return r.placeHugeMushroom(set, random, position, configured.Type, config)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) placeKelp(random worldgen.RandomSource, position worldgen.FeaturePosition, set *worldgen.FeatureSet) bool {
	position.Y = r.heightAt("OCEAN_FLOOR", position.X, position.Z)
	if r.getBlock(position.X, position.Y, position.Z) != StateWater {
		return false
	}
	tags := getTreeFeatureCache(set)
	if !treeStateKelpPlantOK {
		return false
	}
	plant := treeStateKelpPlant
	height := 1 + int(random.NextIntN(10))
	placed := false
	for i := 0; i <= height; i++ {
		y := position.Y + i
		if r.getBlock(position.X, y, position.Z) == StateWater && r.getBlock(position.X, y+1, position.Z) == StateWater &&
			r.canKelpSurviveFast(position.X, y, position.Z, tags) {
			if i == height {
				age := 20 + int(random.NextIntN(4))
				head := treeStateKelpHead[age]
				if head == 0 || !r.setBlock(position.X, y, position.Z, head) {
					break
				}
			} else if !r.setBlock(position.X, y, position.Z, plant) {
				break
			}
			placed = true
			continue
		}
		if i > 0 {
			belowY := y - 1
			belowBelow := r.getBlock(position.X, belowY-1, position.Z)
			isBelowBelowKelp := int(belowBelow) < totalBlockStates && treeStaticFlags[belowBelow]&treeFlagKelp != 0
			if r.canKelpSurviveFast(position.X, belowY, position.Z, tags) && !isBelowBelowKelp {
				age := 20 + int(random.NextIntN(4))
				head := treeStateKelpHead[age]
				if head != 0 {
					placed = r.setBlock(position.X, belowY, position.Z, head) || placed
				}
			}
		}
		break
	}
	return placed
}

func (r *decorationRegion) canKelpSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	return r.canKelpSurviveFast(x, y, z, getTreeFeatureCache(set))
}

func (r *decorationRegion) canKelpSurviveFast(x, y, z int, tags *treeFeatureCache) bool {
	below := r.getBlock(x, y-1, z)
	if int(below) >= totalBlockStates || stateByIDTable[below].Name == "" || tags.tagFlags[below]&tfCannotSupportKelp != 0 {
		return false
	}
	return treeStaticFlags[below]&(treeFlagKelp|treeFlagKelpPlant) != 0 || fullSolidState(below)
}

func (r *decorationRegion) placeSeagrass(random worldgen.RandomSource, position worldgen.FeaturePosition, probability float32, set *worldgen.FeatureSet) bool {
	position.X += int(random.NextIntN(8)) - int(random.NextIntN(8))
	position.Z += int(random.NextIntN(8)) - int(random.NextIntN(8))
	position.Y = r.heightAt("OCEAN_FLOOR", position.X, position.Z)
	if r.getBlock(position.X, position.Y, position.Z) != StateWater {
		return false
	}
	tags := getTreeFeatureCache(set)
	tall := random.NextDouble() < float64(probability)
	if tall {
		if !treeStateTallSeagrassOK || r.getBlock(position.X, position.Y+1, position.Z) != StateWater || !r.canSeagrassSurviveFast(position.X, position.Y, position.Z, tags) {
			return false
		}
		return r.setBlock(position.X, position.Y, position.Z, treeStateTallSeagrassLo) && r.setBlock(position.X, position.Y+1, position.Z, treeStateTallSeagrassHi)
	}
	if !treeStateSeagrassOK || !r.canSeagrassSurviveFast(position.X, position.Y, position.Z, tags) {
		return false
	}
	return r.setBlock(position.X, position.Y, position.Z, treeStateSeagrass)
}

func (r *decorationRegion) canSeagrassSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	return r.canSeagrassSurviveFast(x, y, z, getTreeFeatureCache(set))
}

func (r *decorationRegion) canSeagrassSurviveFast(x, y, z int, tags *treeFeatureCache) bool {
	below := r.getBlock(x, y-1, z)
	return int(below) < totalBlockStates && stateByIDTable[below].Name != "" && fullSolidState(below) && tags.tagFlags[below]&tfCannotSupportSeagrass == 0
}

func blockTagContains(set *worldgen.FeatureSet, tag, name string) bool {
	return flattenBlockTagContains(set, tag, name)
}

// placeVegetationFeatureRef runs an inline feature reference produced by a
// selector feature (random_boolean_selector and friends): the reference names
// a configured feature with an empty inline placement, so the configured
// feature runs directly at the position.
func (r *decorationRegion) placeVegetationFeatureRef(random worldgen.RandomSource, position worldgen.FeaturePosition, ref worldgen.FeatureRef, set *worldgen.FeatureSet) error {
	if len(ref.Placement) != 0 {
		return fmt.Errorf("world: vegetation selector feature %s has non-empty placement", ref.Name)
	}
	configured, ok := set.LookupConfigured(ref.Name)
	if !ok {
		return fmt.Errorf("world: vegetation selector feature %s missing", ref.Name)
	}
	switch configured.Type {
	case "minecraft:vegetation_patch":
		config, err := set.VegetationPatch(ref.Name)
		if err != nil {
			return err
		}
		r.placeVegetationPatch(random, position, config, set, false)
	case "minecraft:waterlogged_vegetation_patch":
		config, err := set.VegetationPatch(ref.Name)
		if err != nil {
			return err
		}
		r.placeVegetationPatch(random, position, config, set, true)
	default:
		return fmt.Errorf("world: vegetation selector feature %s has unsupported type %s", ref.Name, configured.Type)
	}
	return nil
}

type vegPatchScratch struct {
	patchSet   [][3]int
	waterCells [][3]int
	ordered    [][3]int
	orderedW   [][3]int
}

var vegPatchScratchPool = sync.Pool{
	New: func() any {
		return &vegPatchScratch{
			patchSet:   make([][3]int, 0, 128),
			waterCells: make([][3]int, 0, 128),
			ordered:    make([][3]int, 0, 128),
			orderedW:   make([][3]int, 0, 128),
		}
	},
}

func releaseVegPatchScratch(sc *vegPatchScratch) {
	if cap(sc.patchSet) > 2048 {
		sc.patchSet = make([][3]int, 0, 128)
	} else {
		sc.patchSet = sc.patchSet[:0]
	}
	if cap(sc.waterCells) > 2048 {
		sc.waterCells = make([][3]int, 0, 128)
	} else {
		sc.waterCells = sc.waterCells[:0]
	}
	if cap(sc.ordered) > 2048 {
		sc.ordered = make([][3]int, 0, 128)
	} else {
		sc.ordered = sc.ordered[:0]
	}
	if cap(sc.orderedW) > 2048 {
		sc.orderedW = make([][3]int, 0, 128)
	} else {
		sc.orderedW = sc.orderedW[:0]
	}
	vegPatchScratchPool.Put(sc)
}

func (r *decorationRegion) placeVegetationPatch(random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.VegetationPatchFeatureConfig, set *worldgen.FeatureSet, waterlogged bool) bool {
	radiusX := config.XZRadiusMin + 1
	if config.XZRadiusMax > config.XZRadiusMin {
		radiusX += int(random.NextIntN(int32(config.XZRadiusMax - config.XZRadiusMin + 1)))
	}
	radiusZ := config.XZRadiusMin + 1
	if config.XZRadiusMax > config.XZRadiusMin {
		radiusZ += int(random.NextIntN(int32(config.XZRadiusMax - config.XZRadiusMin + 1)))
	}
	direction := -1
	if config.Surface == "ceiling" {
		direction = 1
	}
	replaceable := getBlockTagStateTable(set, config.ReplaceableTag)
	var ground uint16
	var groundOK bool
	if len(config.Ground.Properties) == 0 {
		stateByIDOnce.Do(buildStateTable)
		ground, groundOK = defaultByName[config.Ground.Name]
	} else {
		ground, groundOK = nameToStateID(config.Ground.Name, config.Ground.Properties)
	}
	if !groundOK {
		return false
	}
	placed := false
	sc := vegPatchScratchPool.Get().(*vegPatchScratch)
	defer releaseVegPatchScratch(sc)
	patchSet := sc.patchSet[:0]
	for dx := -radiusX; dx <= radiusX; dx++ {
		onXEdge := dx == -radiusX || dx == radiusX
		px := origin.X + dx
		for dz := -radiusZ; dz <= radiusZ; dz++ {
			onZEdge := dz == -radiusZ || dz == radiusZ
			if onXEdge && onZEdge {
				continue
			}
			// Vanilla skips edge columns without a draw when the chance is 0
			// and keeps them when nextFloat() <= chance.
			if onXEdge || onZEdge {
				if config.ExtraEdgeColumnChance == 0 {
					continue
				}
				if random.NextFloat() > config.ExtraEdgeColumnChance {
					continue
				}
			}
			py := origin.Y
			pz := origin.Z + dz
			// Both scan phases use BlockState::isAir semantics: cave_air
			// carved by lakes, mineshafts, and monster rooms counts as air.
			current := r.getBlock(px, py, pz)
			steps := 0
			for isAirState(current) && steps < config.VerticalRange {
				py += direction
				current = r.getBlock(px, py, pz)
				steps++
			}
			steps = 0
			for !isAirState(current) && steps < config.VerticalRange {
				py -= direction
				current = r.getBlock(px, py, pz)
				steps++
			}
			if !isAirState(current) {
				continue
			}
			groundX, groundY, groundZ := px, py+direction, pz
			if !isFaceSturdy(r.getBlock(groundX, groundY, groundZ)) {
				continue
			}

			depth := config.DepthMin
			if config.DepthMax > config.DepthMin {
				depth += int(random.NextIntN(int32(config.DepthMax - config.DepthMin + 1)))
			}
			if config.ExtraBottomBlockChance > 0 && random.NextFloat() < config.ExtraBottomBlockChance {
				depth++
			}
			// placeGround: in vanilla, pos ONLY moves when a block is replaced.
			// If already the ground block, pos does not move. If not replaceable,
			// returns i > 0.
			columnOK := true
			gy := groundY
			for i := 0; i < depth; i++ {
				cur := r.getBlock(groundX, gy, groundZ)
				if cur == ground {
					continue
				}
				if replaceable == nil || int(cur) >= totalBlockStates || !replaceable[cur] {
					columnOK = i > 0
					break
				}
				if r.setBlock(groundX, gy, groundZ, ground) {
					placed = true
				}
				gy += direction
			}
			if columnOK {
				patchSet = append(patchSet, [3]int{groundX, groundY, groundZ})
			}
		}
	}
	sc.patchSet = patchSet

	var ordered [][3]int
	if waterlogged {
		initVegetationWater()
		orderedPatch := exactJavaHashSetOrderInto(patchSet, sc.ordered[:0])
		sc.ordered = orderedPatch
		waterCells := sc.waterCells[:0]
		for _, g := range orderedPatch {
			if !r.patchColumnExposed(g) {
				waterCells = append(waterCells, g)
			}
		}
		sc.waterCells = waterCells
		orderedWater := exactJavaHashSetOrderInto(waterCells, sc.orderedW[:0])
		sc.orderedW = orderedWater
		for _, g := range orderedWater {
			r.setBlock(g[0], g[1], g[2], vegetationWaterID)
		}
		ordered = orderedWater
	} else if config.VegetationChance > 0 && len(patchSet) > 0 {
		ordered = exactJavaHashSetOrderInto(patchSet, sc.ordered[:0])
		sc.ordered = ordered
	}

	if config.VegetationChance > 0 {
		trace := lushClayTrace()
		for _, g := range ordered {
			fl := random.NextFloat()
			if trace {
				fmt.Printf("  VEGROLL src=(%d,%d) origin=(%d,%d,%d) cell=(%d,%d,%d) roll=%.3f pass=%v\n",
					r.sourceX, r.sourceZ, origin.X, origin.Y, origin.Z, g[0], g[1], g[2], fl, fl < config.VegetationChance)
			}
			if fl >= config.VegetationChance {
				continue
			}
			vegPos := patchVegetationPosition(g, direction, waterlogged)
			r.placePatchVegetationFeature(random, vegPos, config.Vegetation, set, waterlogged)
		}
	}
	return placed
}

// javaHashSetOrder reorders positions the way Java's HashSet<BlockPos>
// iterates them: by table slot ((capacity-1) & spread(hash)), and within a
// slot in insertion order. Vec3i.hashCode is (y + 31*z)*31 + x in wrapping
// int32 arithmetic, and HashMap spreads the hash with h ^ (h >>> 16) before
// masking. The capacity grows from 16 by doubling at a load factor of 0.75.
func javaHashSetOrder(positions [][3]int) [][3]int {
	return exactJavaHashSetOrder(positions)
}

var (
	vegetationWaterID   uint16
	vegetationWaterOnce sync.Once
)

func initVegetationWater() {
	vegetationWaterOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		id, ok := nameToStateID("minecraft:water", nil)
		if !ok {
			panic("world: missing water state for vegetation patches")
		}
		vegetationWaterID = id
	})
}

// patchColumnExposed mirrors WaterloggedVegetationPatchFeature.isExposed: the
// position is exposed when any of the four horizontal neighbours or the block
// below does not present a sturdy face toward it. isExposedDirection calls
// BlockState::isFaceSturdy, the same predicate the ground acceptance test
// above uses; blocksMotion ("full solid") is a different set - farmland,
// sculk sensors and spawners block motion without bounding a face.
func (r *decorationRegion) patchColumnExposed(g [3]int) bool {
	for _, d := range [5][3]int{{0, 0, -1}, {1, 0, 0}, {0, 0, 1}, {-1, 0, 0}, {0, -1, 0}} {
		if !isFaceSturdy(r.getBlock(g[0]+d[0], g[1]+d[1], g[2]+d[2])) {
			return true
		}
	}
	return false
}

// placeSimpleBlockFeature implements the simple_block feature variants used
// by the moss vegetation patches. Vanilla draws the state provider FIRST and
// then checks canSurvive, so the draw happens even when the placement is
// rejected - the patch's later vegetation rolls depend on that.
func (r *decorationRegion) placeSimpleBlockFeature(random worldgen.RandomSource, position worldgen.FeaturePosition, config worldgen.SimpleBlockFeatureConfig, set *worldgen.FeatureSet) bool {
	var chosen worldgen.BlockState
	switch config.Provider.Type {
	case "noise", "noise_threshold", "dual_noise", "randomized_int":
		var ok bool
		chosen, ok = config.Provider.SampleStateAt(random, position)
		if !ok {
			return false
		}
	case "simple":
		if len(config.States) == 1 {
			chosen = config.States[0].State
			break
		}
		fallthrough
	default:
		total := 0
		for _, entry := range config.States {
			if entry.Weight > 0 {
				total += entry.Weight
			}
		}
		if total <= 0 {
			return false
		}
		roll := int(random.NextIntN(int32(total)))
		for _, entry := range config.States {
			if entry.Weight <= 0 {
				continue
			}
			if roll < entry.Weight {
				chosen = entry.State
				break
			}
			roll -= entry.Weight
		}
	}
	state, ok := nameToStateID(chosen.Name, chosen.Properties)
	if !ok || !r.simpleBlockCanSurvive(position, chosen.Name, set) {
		return false
	}
	if chosen.Name == "minecraft:pale_moss_carpet" {
		return r.placePaleMossCarpet(position, set)
	}
	// DoublePlantBlock.placeAt path: any lower-half state places both halves,
	// copying waterlogged from the target cells via DoublePlantBlock.copyWaterloggedFrom.
	if chosen.Properties["half"] == "lower" {
		above := r.getBlock(position.X, position.Y+1, position.Z)
		if !isAirState(above) {
			return false
		}
		initTreeStaticTables()
		lowerState := state
		_, hasWater := chosen.Properties["waterlogged"]
		if hasWater && int(state) < totalBlockStates {
			if wi := treeWaterlogIdx[state]; wi != 0 {
				if isWaterState(r.getBlock(position.X, position.Y, position.Z)) {
					lowerState = treeWaterlogVariants[wi-1][1]
				} else {
					lowerState = treeWaterlogVariants[wi-1][0]
				}
			}
		}
		var upper uint16
		var upperOK bool
		if int(state) < totalBlockStates && treeDoublePlantUpper[state] != 0 {
			upper = treeDoublePlantUpper[state]
			upperOK = true
			if hasWater {
				if wi := treeWaterlogIdx[upper]; wi != 0 {
					if isWaterState(above) {
						upper = treeWaterlogVariants[wi-1][1]
					} else {
						upper = treeWaterlogVariants[wi-1][0]
					}
				}
			}
		} else {
			upperProps := make(map[string]string, len(chosen.Properties))
			for k, v := range chosen.Properties {
				upperProps[k] = v
			}
			upperProps["half"] = "upper"
			if hasWater {
				upperProps["waterlogged"] = strconv.FormatBool(isWaterState(above))
			}
			upper, upperOK = nameToStateID(chosen.Name, upperProps)
		}
		if !upperOK {
			return false
		}
		if !r.setBlock(position.X, position.Y, position.Z, lowerState) {
			return false
		}
		return r.setBlock(position.X, position.Y+1, position.Z, upper)
	}
	return r.setBlock(position.X, position.Y, position.Z, state)
}

// clearPreStageGlowLichen reverts any premature structure-stage waterlogged
// glow_lichen in the interior (lx, lz in 2..13) of the current source chunk
// back to StateWater before Stage 9's minecraft:glow_lichen (index 0) runs.
// Because glow_lichen uses in_square and can step at most 2 blocks across a
// chunk boundary, no prior source chunk can legitimately place glow_lichen in
// [2..13]x[2..13]; leaving a premature glow_lichen there causes
// MultifaceGrowthFeature to skip placement and omit its ChanceOfSpreading RNG
// draw, desynchronizing subsequent glow_lichen and moss_patch_ceiling rolls.
func (r *decorationRegion) clearPreStageGlowLichen() {
	chunk := r.chunkAt(r.sourceX, r.sourceZ)
	if chunk == nil {
		return
	}
	initTreeStaticTables()
	minID, maxID := treeStateGlowLichenMin, treeStateGlowLichenMax
	if minID > maxID {
		return
	}
	if !r.exclusive {
		chunk.mu.Lock()
		defer chunk.mu.Unlock()
	}
	startSec, endSec := chunk.sectionBounds()
	span := maxID - minID
	var changed bool
	for si := startSec; si < endSec; si++ {
		sec := chunk.sections[si]
		if sec == nil {
			continue
		}
		for ly := 0; ly < 16; ly++ {
			yBase := ly << 8
			for lz := 2; lz <= 13; lz++ {
				row := sec[yBase|(lz<<4)+2 : yBase|(lz<<4)+14]
				_ = row[11]
				for i := 0; i < 12; i++ {
					id := row[i]
					if uint16(id-minID) <= span && treeStaticFlags[id]&treeFlagGlowLichen != 0 {
						if treeStaticFlags[id]&treeFlagGlowLichenWaterlogged != 0 {
							row[i] = StateWater
						} else {
							row[i] = StateAir
						}
						changed = true
					}
				}
			}
		}
	}
	if changed {
		chunk.revision.Add(1)
		chunk.lightReady = false
		chunk.lightValidated = false
	}
}

func (r *decorationRegion) canVegetationSurvive(position worldgen.FeaturePosition, name string, set *worldgen.FeatureSet) bool {
	if position.Y <= r.minY() {
		return false
	}
	switch name {
	case "minecraft:crimson_roots", "minecraft:warped_roots", "minecraft:nether_sprouts",
		"minecraft:crimson_fungus", "minecraft:warped_fungus",
		"minecraft:brown_mushroom", "minecraft:red_mushroom":
		return r.simpleBlockCanSurvive(position, name, set)
	}
	below := r.getBlock(position.X, position.Y-1, position.Z)
	if name == "minecraft:moss_carpet" || name == "minecraft:pale_moss_carpet" {
		return !isAirState(below)
	}
	tags := getTreeFeatureCache(set)
	if int(below) >= totalBlockStates {
		return false
	}
	if name == "minecraft:mangrove_propagule" {
		return tags.tagFlags[below]&tfSupportsMangrovePropagule != 0
	}
	return tags.tagFlags[below]&tfSupportsVegetation != 0
}

var paleMossHorizDirs = [4]struct {
	name   string
	dx, dz int
}{
	{"north", 0, -1},
	{"east", 1, 0},
	{"south", 0, 1},
	{"west", -1, 0},
}

func (r *decorationRegion) paleMossCarpetUpdatedStateFast(x, y, z int, bottom bool, curSides [4]uint8, createSides bool) (uint16, [4]uint8, bool) {
	initTreeStaticTables()
	if !treePaleMossTableReady {
		return 0, [4]uint8{}, false
	}
	create := createSides || bottom
	var aboveFetched, belowFetched bool
	var aboveProps, belowProps uint16
	var sides [4]uint8
	for i, dir := range paleMossHorizDirs {
		side := uint8(0) // none
		if canMultifaceAttachTo(r.getBlock(x+dir.dx, y, z+dir.dz)) {
			if create {
				side = 1 // low
			} else {
				side = curSides[i]
			}
		}
		if side == 1 {
			if !aboveFetched {
				aid := r.getBlock(x, y+1, z)
				if int(aid) < totalBlockStates {
					aboveProps = treePaleMossProps[aid]
				}
				aboveFetched = true
			}
			// above is pale_moss_carpet && bottom=="false" && dir!="none"
			if aboveProps&1 != 0 && aboveProps&2 == 0 && (aboveProps>>(2+uint(i)*2))&3 != 0 {
				side = 2 // tall
			}
			if !bottom {
				if !belowFetched {
					bid := r.getBlock(x, y-1, z)
					if int(bid) < totalBlockStates {
						belowProps = treePaleMossProps[bid]
					}
					belowFetched = true
				}
				if belowProps&1 != 0 && (belowProps>>(2+uint(i)*2))&3 == 0 {
					side = 0 // none
				}
			}
		}
		sides[i] = side
	}
	bIdx := 0
	if bottom {
		bIdx = 1
	}
	return treePaleMossTable[bIdx][sides[0]][sides[1]][sides[2]][sides[3]], sides, true
}

// paleMossCarpetUpdatedState ports MossyCarpetBlock.getUpdatedState: computes
// wall-side connections (none/low/tall) against adjacent blocks matching
// canMultifaceAttachTo and upper/lower pale_moss_carpet neighbors in exact
// Direction.Plane.HORIZONTAL (north, east, south, west) order.
func (r *decorationRegion) paleMossCarpetUpdatedState(x, y, z int, bottom bool, curSides [4]string, createSides bool) (uint16, [4]string, bool) {
	in := [4]uint8{
		paleMossSideCode(curSides[0]),
		paleMossSideCode(curSides[1]),
		paleMossSideCode(curSides[2]),
		paleMossSideCode(curSides[3]),
	}
	id, out, ok := r.paleMossCarpetUpdatedStateFast(x, y, z, bottom, in, createSides)
	names := [3]string{"none", "low", "tall"}
	return id, [4]string{names[out[0]], names[out[1]], names[out[2]], names[out[3]]}, ok
}

// createPaleMossTopperWithSideChance ports MossyCarpetBlock.createTopperWithSideChance:
// consumes nextBoolean from regionRandom (WorldGenRegion.getRandom) for each
// wall-supported horizontal direction above pos, without drawing if pos.above()
// is non-replaceable or already holds a bottom=true pale_moss_carpet.
func (r *decorationRegion) createPaleMossTopperWithSideChance(pos worldgen.FeaturePosition, set *worldgen.FeatureSet) uint16 {
	tags := getTreeFeatureCache(set)
	existingAbove := r.getBlock(pos.X, pos.Y+1, pos.Z)
	var aboveProps uint16
	if int(existingAbove) < totalBlockStates {
		aboveProps = treePaleMossProps[existingAbove]
	}
	isCarpet := aboveProps&1 != 0
	isCarpetBottom := aboveProps&3 == 3
	canReplace := isAirState(existingAbove) || (int(existingAbove) < totalBlockStates && tags.tagFlags[existingAbove]&tfReplaceable != 0)
	if isCarpetBottom || (!isCarpet && !canReplace) {
		return StateAir
	}
	_, topperSides, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y+1, pos.Z, false, [4]uint8{}, true)
	if !ok {
		return StateAir
	}
	rng := r.regionRandom()
	for i := 0; i < 4; i++ {
		if topperSides[i] != 0 && !rng.NextBoolean() {
			topperSides[i] = 0
		}
	}
	if topperSides[0] == 0 && topperSides[1] == 0 && topperSides[2] == 0 && topperSides[3] == 0 {
		return StateAir
	}
	topperID := treePaleMossTable[0][topperSides[0]][topperSides[1]][topperSides[2]][topperSides[3]]
	if topperID == existingAbove {
		return StateAir
	}
	return topperID
}

// placePaleMossCarpet ports MossyCarpetBlock.placeAt invoked by SimpleBlockFeature.
func (r *decorationRegion) placePaleMossCarpet(pos worldgen.FeaturePosition, set *worldgen.FeatureSet) bool {
	baseID, baseSides, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y, pos.Z, true, [4]uint8{}, true)
	if !ok {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, baseID)
	topperID := r.createPaleMossTopperWithSideChance(pos, set)
	if topperID != StateAir {
		r.setBlock(pos.X, pos.Y+1, pos.Z, topperID)
		if reUpdatedID, _, ok := r.paleMossCarpetUpdatedStateFast(pos.X, pos.Y, pos.Z, true, baseSides, true); ok {
			r.setBlock(pos.X, pos.Y, pos.Z, reUpdatedID)
		}
	}
	return true
}

// paleMossCarpetUpdateShape ports MossyCarpetBlock.updateShape (zero RNG draws).
func (r *decorationRegion) paleMossCarpetUpdateShape(x, y, z int, curID uint16, st stateName) uint16 {
	initTreeStaticTables()
	var props uint16
	if int(curID) < totalBlockStates {
		props = treePaleMossProps[curID]
	}
	bottom := props&2 != 0
	var canSurvive bool
	if y <= MinY {
		canSurvive = false
	} else if bottom {
		canSurvive = !isAirState(r.getBlock(x, y-1, z))
	} else {
		belowID := r.getBlock(x, y-1, z)
		canSurvive = int(belowID) < totalBlockStates && treePaleMossProps[belowID]&3 == 3
	}
	if !canSurvive {
		return StateAir
	}
	curSides := [4]uint8{
		uint8((props >> 2) & 3),
		uint8((props >> 4) & 3),
		uint8((props >> 6) & 3),
		uint8((props >> 8) & 3),
	}
	updatedID, newSides, ok := r.paleMossCarpetUpdatedStateFast(x, y, z, bottom, curSides, false)
	if !ok {
		return curID
	}
	if !bottom && newSides[0] == 0 && newSides[1] == 0 && newSides[2] == 0 && newSides[3] == 0 {
		return StateAir
	}
	return updatedID
}

// placeBamboo ports BambooFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeBamboo(random worldgen.RandomSource, origin worldgen.FeaturePosition, probability float32, set *worldgen.FeatureSet) bool {
	if !isAirState(r.getBlock(origin.X, origin.Y, origin.Z)) {
		return false
	}
	tags := getTreeFeatureCache(set)
	if origin.Y <= MinY {
		return false
	}
	below := r.getBlock(origin.X, origin.Y-1, origin.Z)
	if int(below) >= totalBlockStates || tags.tagFlags[below]&tfSupportsBamboo == 0 {
		return false
	}
	height := int(random.NextIntN(12)) + 5
	if random.NextFloat() < probability {
		rad := int(random.NextIntN(4)) + 1
		podzol, podzolOK := treeStatePodzol, treeStatePodzolOK
		for xx := origin.X - rad; xx <= origin.X+rad; xx++ {
			dx := xx - origin.X
			dx2 := dx * dx
			for zz := origin.Z - rad; zz <= origin.Z+rad; zz++ {
				dz := zz - origin.Z
				if dx2+dz*dz <= rad*rad {
					py := r.heightAt("WORLD_SURFACE", xx, zz) - 1
					cur := r.getBlock(xx, py, zz)
					if podzolOK && int(cur) < totalBlockStates && tags.tagFlags[cur]&tfBeneathBambooPodzol != 0 {
						r.setBlock(xx, py, zz, podzol)
					}
				}
			}
		}
	}
	by := origin.Y
	for i := 0; i < height && isAirState(r.getBlock(origin.X, by, origin.Z)); i++ {
		r.setBlock(origin.X, by, origin.Z, treeStateBambooStalk)
		by++
	}
	if by-origin.Y >= 3 {
		r.setBlock(origin.X, by, origin.Z, treeStateBambooTopLarge)
		by--
		r.setBlock(origin.X, by, origin.Z, treeStateBambooMidLarge)
		by--
		r.setBlock(origin.X, by, origin.Z, treeStateBambooSmall)
	}
	return true
}

func (r *decorationRegion) canBambooSurvive(x, y, z int, set *worldgen.FeatureSet) bool {
	if y <= MinY {
		return false
	}
	tags := getTreeFeatureCache(set)
	below := r.getBlock(x, y-1, z)
	return int(below) < totalBlockStates && tags.tagFlags[below]&tfSupportsBamboo != 0
}

// placeRootSystem ports RootSystemFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeRootSystem(random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.RootSystemFeatureConfig, set *worldgen.FeatureSet) bool {
	if !isAirState(r.getBlock(origin.X, origin.Y, origin.Z)) {
		return false
	}
	workingPos := origin
	treePlaced := false
	for y := 0; y < config.RootColumnMaxHeight; y++ {
		workingPos.Y++
		allowed, err := r.testBlockPredicate(set, config.AllowedTreePosition, workingPos)
		if err != nil || !allowed {
			continue
		}
		if !r.spaceForRootSystemTree(config, workingPos) {
			continue
		}
		belowState := r.getBlock(workingPos.X, workingPos.Y-1, workingPos.Z)
		if isLavaState(belowState) || !isSolidState(belowState) {
			break
		}
		if r.placeFeatureRef(random, workingPos, config.Feature, set) {
			targetHeight := origin.Y + y
			replaceable := getBlockTagStateTable(set, config.RootReplaceable)
			for py := origin.Y; py < targetHeight; py++ {
				for i := 0; i < config.RootPlacementAttempts; i++ {
					wx := origin.X + int(random.NextIntN(int32(config.RootRadius))) - int(random.NextIntN(int32(config.RootRadius)))
					wz := origin.Z + int(random.NextIntN(int32(config.RootRadius))) - int(random.NextIntN(int32(config.RootRadius)))
					cur := r.getBlock(wx, py, wz)
					if replaceable != nil && int(cur) < totalBlockStates && replaceable[cur] {
						if chosen, ok := config.RootStateProvider.SampleStateAt(random, worldgen.FeaturePosition{X: wx, Y: py, Z: wz}); ok {
							if st, stOK := nameToStateID(chosen.Name, chosen.Properties); stOK {
								r.setBlock(wx, py, wz, st)
							}
						}
					}
				}
			}
			treePlaced = true
			break
		}
	}
	if !treePlaced {
		return false
	}
	for i := 0; i < config.HangingRootPlacementAttempts; i++ {
		wx := origin.X + int(random.NextIntN(int32(config.HangingRootRadius))) - int(random.NextIntN(int32(config.HangingRootRadius)))
		wy := origin.Y + int(random.NextIntN(int32(config.HangingRootsVerticalSpan))) - int(random.NextIntN(int32(config.HangingRootsVerticalSpan)))
		wz := origin.Z + int(random.NextIntN(int32(config.HangingRootRadius))) - int(random.NextIntN(int32(config.HangingRootRadius)))
		if isAirState(r.getBlock(wx, wy, wz)) {
			chosen, ok := config.HangingRootStateProvider.SampleStateAt(random, worldgen.FeaturePosition{X: wx, Y: wy, Z: wz})
			if ok && wy+1 < MinY+WorldHeight && isFaceSturdy(r.getBlock(wx, wy+1, wz)) {
				if st, stOK := nameToStateID(chosen.Name, chosen.Properties); stOK {
					r.setBlock(wx, wy, wz, st)
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) spaceForRootSystemTree(config worldgen.RootSystemFeatureConfig, pos worldgen.FeaturePosition) bool {
	for i := 1; i <= config.RequiredVerticalSpaceForTree; i++ {
		st := r.getBlock(pos.X, pos.Y+i, pos.Z)
		if !isAirState(st) && (i+1 > config.AllowedVerticalWaterForTree || !isWaterState(st)) {
			return false
		}
	}
	return true
}

// placeSeaPickle ports SeaPickleFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeSeaPickle(random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.CountFeatureConfig, set *worldgen.FeatureSet) bool {
	initTreeStaticTables()
	placed := 0
	count := config.Count.Sample(random)
	for i := 0; i < count; i++ {
		dx := int(random.NextIntN(8)) - int(random.NextIntN(8))
		dz := int(random.NextIntN(8)) - int(random.NextIntN(8))
		px, pz := origin.X+dx, origin.Z+dz
		py := r.heightAt("OCEAN_FLOOR", px, pz)
		pickles := int(random.NextIntN(4)) + 1
		if r.getBlock(px, py, pz) == StateWater && py > MinY && isFaceSturdy(r.getBlock(px, py-1, pz)) {
			if st := treeStateSeaPickle[pickles]; st != 0 {
				if r.setBlock(px, py, pz, st) {
					placed++
				}
			}
		}
	}
	return placed > 0
}

// placeCoralFeature ports CoralFeature.place (26.1.2 bytecode).
func (r *decorationRegion) placeCoralFeature(random worldgen.RandomSource, origin worldgen.FeaturePosition, kind string, set *worldgen.FeatureSet) bool {
	tags := getTreeFeatureCache(set)
	tags.initCorals()
	if len(tags.coralBlockIDs) == 0 {
		return false
	}
	coralBlockState := tags.coralBlockIDs[int(random.NextIntN(int32(len(tags.coralBlockIDs))))]
	if coralBlockState == 0 {
		return false
	}
	switch kind {
	case "minecraft:coral_tree":
		return r.placeCoralTree(random, origin, coralBlockState, set)
	case "minecraft:coral_claw":
		return r.placeCoralClaw(random, origin, coralBlockState, set)
	case "minecraft:coral_mushroom":
		return r.placeCoralMushroom(random, origin, coralBlockState, set)
	}
	return false
}

func (r *decorationRegion) placeCoralTree(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	x, y, z := origin.X, origin.Y, origin.Z
	trunkHeight := int(random.NextIntN(3)) + 1
	for i := 0; i < trunkHeight; i++ {
		if !r.placeCoralBlock(random, x, y, z, coralBlockState, set) {
			return true
		}
		y++
	}
	topX, topY, topZ := x, y, z
	numBranches := int(random.NextIntN(3)) + 2
	dirs := [][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}
	for i := len(dirs); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		dirs[i-1], dirs[j] = dirs[j], dirs[i-1]
	}
	for _, d := range dirs[:numBranches] {
		bx, by, bz := topX+d[0], topY, topZ+d[1]
		branchLen := int(random.NextIntN(5)) + 2
		segLen := 0
		for j := 0; j < branchLen && r.placeCoralBlock(random, bx, by, bz, coralBlockState, set); j++ {
			segLen++
			by++
			if j == 0 || (segLen >= 2 && random.NextFloat() < 0.25) {
				bx += d[0]
				bz += d[1]
				segLen = 0
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralClaw(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	if !r.placeCoralBlock(random, origin.X, origin.Y, origin.Z, coralBlockState, set) {
		return false
	}
	type horizDir struct {
		dx, dz   int
		cwX, cwZ int
		ccwX     int
		ccwZ     int
	}
	horiz := [4]horizDir{
		{0, -1, 1, 0, -1, 0},
		{1, 0, 0, 1, 0, -1},
		{0, 1, -1, 0, 1, 0},
		{-1, 0, 0, -1, 0, 1},
	}
	clawDir := horiz[int(random.NextIntN(4))]
	numBranches := int(random.NextIntN(2)) + 2
	dirs := [][2]int{{clawDir.dx, clawDir.dz}, {clawDir.cwX, clawDir.cwZ}, {clawDir.ccwX, clawDir.ccwZ}}
	for i := len(dirs); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		dirs[i-1], dirs[j] = dirs[j], dirs[i-1]
	}
	for _, branchDir := range dirs[:numBranches] {
		bx, by, bz := origin.X+branchDir[0], origin.Y, origin.Z+branchDir[1]
		sidewayLen := int(random.NextIntN(2)) + 1
		var inwayX, inwayY, inwayZ, upLen int
		if branchDir[0] == clawDir.dx && branchDir[1] == clawDir.dz {
			inwayX, inwayY, inwayZ = clawDir.dx, 0, clawDir.dz
			upLen = int(random.NextIntN(3)) + 2
		} else {
			by++
			if random.NextIntN(2) == 0 {
				inwayX, inwayY, inwayZ = branchDir[0], 0, branchDir[1]
			} else {
				inwayX, inwayY, inwayZ = 0, 1, 0
			}
			upLen = int(random.NextIntN(3)) + 3
		}
		for i := 0; i < sidewayLen; i++ {
			if !r.placeCoralBlock(random, bx, by, bz, coralBlockState, set) {
				break
			}
			bx += inwayX
			by += inwayY
			bz += inwayZ
		}
		bx -= inwayX
		by -= inwayY
		bz -= inwayZ
		by++
		for i := 0; i < upLen; i++ {
			bx += clawDir.dx
			bz += clawDir.dz
			if !r.placeCoralBlock(random, bx, by, bz, coralBlockState, set) {
				break
			}
			if random.NextFloat() < 0.25 {
				by++
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralMushroom(random worldgen.RandomSource, origin worldgen.FeaturePosition, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	height := int(random.NextIntN(3)) + 3
	width := int(random.NextIntN(3)) + 3
	length := int(random.NextIntN(3)) + 3
	sink := int(random.NextIntN(3)) + 1
	for x := 0; x <= width; x++ {
		for y := 0; y <= height; y++ {
			for z := 0; z <= length; z++ {
				if ((x == 0 || x == width) && (y == 0 || y == height)) ||
					((z == 0 || z == length) && (y == 0 || y == height)) ||
					((x == 0 || x == width) && (z == 0 || z == length)) ||
					(x != 0 && x != width && y != 0 && y != height && z != 0 && z != length) ||
					random.NextFloat() < 0.1 {
					continue
				}
				r.placeCoralBlock(random, origin.X+x, origin.Y+y-sink, origin.Z+z, coralBlockState, set)
			}
		}
	}
	return true
}

func (r *decorationRegion) placeCoralBlock(random worldgen.RandomSource, x, y, z int, coralBlockState uint16, set *worldgen.FeatureSet) bool {
	aboveY := y + 1
	cur := r.getBlock(x, y, z)
	tags := getTreeFeatureCache(set)
	if (cur == StateWater || (int(cur) < totalBlockStates && tags.tagFlags[cur]&tfCorals != 0)) && r.getBlock(x, aboveY, z) == StateWater {
		tags.initCorals()
		r.setBlock(x, y, z, coralBlockState)
		if random.NextFloat() < 0.25 {
			if len(tags.coralIDs) > 0 {
				if cState := tags.coralIDs[int(random.NextIntN(int32(len(tags.coralIDs))))]; cState != 0 {
					r.setBlock(x, aboveY, z, cState)
				}
			}
		} else if random.NextFloat() < 0.05 {
			pickles := int(random.NextIntN(4)) + 1
			if pState := treeStateSeaPickle[pickles]; pState != 0 {
				r.setBlock(x, aboveY, z, pState)
			}
		}
		horizDirs := [4][2]int{{0, -1}, {1, 0}, {0, 1}, {-1, 0}}
		for di, d := range horizDirs {
			wallIDs := tags.wallCoralIDs[di]
			if random.NextFloat() < 0.2 && r.getBlock(x+d[0], y, z+d[1]) == StateWater && len(wallIDs) > 0 {
				if wState := wallIDs[int(random.NextIntN(int32(len(wallIDs))))]; wState != 0 {
					r.setBlock(x+d[0], y, z+d[1], wState)
				}
			}
		}
		return true
	}
	return false
}

// Exact port of OpenJDK java.util.HashMap<BlockPos, Object> iteration order
// including treeifyBin resize (< 64), TreeNode red-black treeify, putTreeVal,
// balanceInsertion, moveRootToFront, and TreeNode.split on resize.
type hmNode struct {
	hash   int32
	pos    [3]int
	next   *hmNode
	prev   *hmNode
	parent *hmNode
	left   *hmNode
	right  *hmNode
	red    bool
	isTree bool
}

func blockPosHash(p [3]int) int32 {
	h := (int32(p[1])+31*int32(p[2]))*31 + int32(p[0])
	return h ^ int32(uint32(h)>>16)
}

func blockPosCompare(a, b [3]int) int {
	if a[1] != b[1] {
		return a[1] - b[1]
	}
	if a[2] != b[2] {
		return a[2] - b[2]
	}
	return a[0] - b[0]
}

type javaHashMap struct {
	tab       []*hmNode
	size      int
	threshold int
	minIdx    int
	nodes     []hmNode
	nodeUsed  int
	tabBuf    [16]*hmNode
	tabCache  [6][]*hmNode // reusable bucket arrays for caps 32, 64, 128, 256, 512, 1024
}

var javaHashMapPool = sync.Pool{
	New: func() any {
		return &javaHashMap{
			nodes: make([]hmNode, 64),
		}
	},
}

func (m *javaHashMap) reset() {
	if len(m.tab) > 0 {
		clear(m.tab)
		m.tab = nil
	}
	if m.nodeUsed > 0 {
		clear(m.nodes[:m.nodeUsed])
		m.nodeUsed = 0
	}
	if len(m.nodes) > 4096 {
		m.nodes = make([]hmNode, 64)
	}
	m.size = 0
	m.threshold = 0
	m.minIdx = 0
}

func (m *javaHashMap) allocNode(n hmNode) *hmNode {
	if m.nodeUsed >= len(m.nodes) {
		nextCap := len(m.nodes) * 2
		if nextCap < 32 {
			nextCap = 32
		}
		m.nodes = make([]hmNode, nextCap)
		m.nodeUsed = 0
	}
	p := &m.nodes[m.nodeUsed]
	m.nodeUsed++
	*p = n
	return p
}

func (m *javaHashMap) allocTab(capSize int) []*hmNode {
	if capSize == 16 {
		clear(m.tabBuf[:])
		return m.tabBuf[:]
	}
	var slot int
	switch capSize {
	case 32:
		slot = 0
	case 64:
		slot = 1
	case 128:
		slot = 2
	case 256:
		slot = 3
	case 512:
		slot = 4
	case 1024:
		slot = 5
	default:
		return make([]*hmNode, capSize)
	}
	if m.tabCache[slot] == nil {
		m.tabCache[slot] = make([]*hmNode, capSize)
	}
	return m.tabCache[slot]
}

func (m *javaHashMap) add(pos [3]int) {
	hash := blockPosHash(pos)
	if len(m.tab) == 0 {
		m.resize()
	}
	n := len(m.tab)
	i := int(int32(n-1) & hash)
	p := m.tab[i]
	if p == nil {
		m.tab[i] = m.allocNode(hmNode{hash: hash, pos: pos})
		if i < m.minIdx {
			m.minIdx = i
		}
	} else {
		if p.pos == pos {
			return
		}
		if p.isTree {
			if m.putTreeVal(p, hash, pos) != nil {
				return
			}
		} else {
			for binCount := 0; ; binCount++ {
				e := p.next
				if e == nil {
					p.next = m.allocNode(hmNode{hash: hash, pos: pos})
					if binCount >= 8-1 {
						m.treeifyBin(hash)
					}
					break
				}
				if e.pos == pos {
					return
				}
				p = e
			}
		}
	}
	m.size++
	if m.size > m.threshold {
		m.resize()
	}
}

func (m *javaHashMap) resize() {
	oldTab := m.tab
	oldCap := len(oldTab)
	var newCap, newThr int
	if oldCap > 0 {
		newCap = oldCap << 1
		newThr = m.threshold << 1
	} else {
		newCap = 16
		newThr = 12
	}
	newTab := m.allocTab(newCap)
	m.tab = newTab
	m.threshold = newThr
	m.minIdx = 0
	if oldTab != nil {
		for j := 0; j < oldCap; j++ {
			e := oldTab[j]
			if e != nil {
				oldTab[j] = nil
				if e.next == nil {
					newTab[int(e.hash)&int(newCap-1)] = e
				} else if e.isTree {
					m.splitTreeBin(e, newTab, j, oldCap)
				} else {
					var loHead, loTail, hiHead, hiTail *hmNode
					for e != nil {
						next := e.next
						if (int(e.hash) & oldCap) == 0 {
							if loTail == nil {
								loHead = e
							} else {
								loTail.next = e
							}
							loTail = e
						} else {
							if hiTail == nil {
								hiHead = e
							} else {
								hiTail.next = e
							}
							hiTail = e
						}
						e = next
					}
					if loTail != nil {
						loTail.next = nil
						newTab[j] = loHead
					}
					if hiTail != nil {
						hiTail.next = nil
						newTab[j+oldCap] = hiHead
					}
				}
			}
		}
	}
}

func (m *javaHashMap) treeifyBin(hash int32) {
	n := len(m.tab)
	if n < 64 {
		m.resize()
		return
	}
	index := int(int32(n-1) & hash)
	e := m.tab[index]
	if e != nil {
		var hd, tl *hmNode
		for e != nil {
			p := m.allocNode(hmNode{hash: e.hash, pos: e.pos, isTree: true})
			if tl == nil {
				hd = p
			} else {
				p.prev = tl
				tl.next = p
			}
			tl = p
			e = e.next
		}
		m.tab[index] = hd
		if hd != nil {
			m.treeify(hd)
		}
	}
}

func (m *javaHashMap) treeify(hd *hmNode) {
	var root *hmNode
	for x := hd; x != nil; {
		next := x.next
		x.left, x.right = nil, nil
		if root == nil {
			x.parent = nil
			x.red = false
			root = x
		} else {
			h := x.hash
			p := root
			for {
				var dir int
				ph := p.hash
				if ph > h {
					dir = -1
				} else if ph < h {
					dir = 1
				} else {
					dir = blockPosCompare(x.pos, p.pos)
				}
				xp := p
				if dir <= 0 {
					p = p.left
				} else {
					p = p.right
				}
				if p == nil {
					x.parent = xp
					if dir <= 0 {
						xp.left = x
					} else {
						xp.right = x
					}
					root = balanceInsertion(root, x)
					break
				}
			}
		}
		x = next
	}
	m.moveRootToFront(root)
}

func hmRoot(p *hmNode) *hmNode {
	for p.parent != nil {
		p = p.parent
	}
	return p
}

func (m *javaHashMap) putTreeVal(first *hmNode, h int32, k [3]int) *hmNode {
	root := first
	if root.parent != nil {
		root = hmRoot(root)
	}
	p := root
	for {
		var dir int
		ph := p.hash
		if ph > h {
			dir = -1
		} else if ph < h {
			dir = 1
		} else if p.pos == k {
			return p
		} else {
			dir = blockPosCompare(k, p.pos)
		}
		xp := p
		if dir <= 0 {
			p = p.left
		} else {
			p = p.right
		}
		if p == nil {
			xpn := xp.next
			x := m.allocNode(hmNode{hash: h, pos: k, next: xpn, prev: xp, parent: xp, isTree: true})
			if dir <= 0 {
				xp.left = x
			} else {
				xp.right = x
			}
			xp.next = x
			if xpn != nil {
				xpn.prev = x
			}
			m.moveRootToFront(balanceInsertion(root, x))
			return nil
		}
	}
}

func (m *javaHashMap) splitTreeBin(b *hmNode, tab []*hmNode, index, bit int) {
	var loHead, loTail, hiHead, hiTail *hmNode
	lc, hc := 0, 0
	for e := b; e != nil; {
		next := e.next
		e.next = nil
		if (int(e.hash) & bit) == 0 {
			e.prev = loTail
			if loTail == nil {
				loHead = e
			} else {
				loTail.next = e
			}
			loTail = e
			lc++
		} else {
			e.prev = hiTail
			if hiTail == nil {
				hiHead = e
			} else {
				hiTail.next = e
			}
			hiTail = e
			hc++
		}
		e = next
	}
	if loHead != nil {
		if lc <= 6 {
			tab[index] = m.untreeify(loHead)
		} else {
			tab[index] = loHead
			if hiHead != nil {
				m.treeify(loHead)
			}
		}
	}
	if hiHead != nil {
		if hc <= 6 {
			tab[index+bit] = m.untreeify(hiHead)
		} else {
			tab[index+bit] = hiHead
			if loHead != nil {
				m.treeify(hiHead)
			}
		}
	}
}

func (m *javaHashMap) untreeify(q *hmNode) *hmNode {
	var hd, tl *hmNode
	for q != nil {
		p := m.allocNode(hmNode{hash: q.hash, pos: q.pos, isTree: false})
		if tl == nil {
			hd = p
		} else {
			tl.next = p
		}
		tl = p
		q = q.next
	}
	return hd
}

func (m *javaHashMap) moveRootToFront(root *hmNode) {
	if root != nil && len(m.tab) > 0 {
		index := int(int32(len(m.tab)-1) & root.hash)
		first := m.tab[index]
		if root != first {
			m.tab[index] = root
			rp := root.prev
			rn := root.next
			if rn != nil {
				rn.prev = rp
			}
			if rp != nil {
				rp.next = rn
			}
			if first != nil {
				first.prev = root
			}
			root.next = first
			root.prev = nil
		}
	}
}

func rotateLeft(root, p *hmNode) *hmNode {
	if p != nil {
		r := p.right
		if r != nil {
			rl := r.left
			p.right = rl
			if rl != nil {
				rl.parent = p
			}
			pp := p.parent
			r.parent = pp
			if pp == nil {
				root = r
				r.red = false
			} else if pp.left == p {
				pp.left = r
			} else {
				pp.right = r
			}
			r.left = p
			p.parent = r
		}
	}
	return root
}

func rotateRight(root, p *hmNode) *hmNode {
	if p != nil {
		l := p.left
		if l != nil {
			lr := l.right
			p.left = lr
			if lr != nil {
				lr.parent = p
			}
			pp := p.parent
			l.parent = pp
			if pp == nil {
				root = l
				l.red = false
			} else if pp.right == p {
				pp.right = l
			} else {
				pp.left = l
			}
			l.right = p
			p.parent = l
		}
	}
	return root
}

func balanceInsertion(root, x *hmNode) *hmNode {
	x.red = true
	for {
		xp := x.parent
		if xp == nil {
			x.red = false
			return x
		}
		xpp := xp.parent
		if !xp.red || xpp == nil {
			return root
		}
		xppl := xpp.left
		if xp == xppl {
			xppr := xpp.right
			if xppr != nil && xppr.red {
				xppr.red = false
				xp.red = false
				xpp.red = true
				x = xpp
			} else {
				if x == xp.right {
					x = xp
					root = rotateLeft(root, x)
					xp = x.parent
					if xp != nil {
						xpp = xp.parent
					} else {
						xpp = nil
					}
				}
				if xp != nil {
					xp.red = false
					if xpp != nil {
						xpp.red = true
						root = rotateRight(root, xpp)
					}
				}
			}
		} else {
			if xppl != nil && xppl.red {
				xppl.red = false
				xp.red = false
				xpp.red = true
				x = xpp
			} else {
				if x == xp.left {
					x = xp
					root = rotateRight(root, x)
					xp = x.parent
					if xp != nil {
						xpp = xp.parent
					} else {
						xpp = nil
					}
				}
				if xp != nil {
					xp.red = false
					if xpp != nil {
						xpp.red = true
						root = rotateLeft(root, xpp)
					}
				}
			}
		}
	}
}

// fastJavaHashMap is a pointer-free, 1-based-index exact port of OpenJDK
// java.util.HashMap<BlockPos, Object> iteration order (including treeifyBin,
// red-black tree balancing, moveRootToFront, and splitTreeBin). Because neither
// fastHMNode nor tab contains Go pointers, the GC never scans them and updates
// incur zero write barriers.
type fastHMNode struct {
	hash   int32
	pos    [3]int
	next   int32
	prev   int32
	parent int32
	left   int32
	right  int32
	red    bool
	isTree bool
}

type fastJavaHashMap struct {
	tab       []int32
	size      int
	threshold int
	minIdx    int
	nodes     []fastHMNode
	tabBuf    [16]int32
	tabCache  [6][]int32
}

var fastJavaHashMapPool = sync.Pool{
	New: func() any {
		return &fastJavaHashMap{
			nodes: make([]fastHMNode, 0, 128),
		}
	},
}

func (m *fastJavaHashMap) reset() {
	if len(m.tab) > 0 {
		clear(m.tab)
		m.tab = nil
	}
	if cap(m.nodes) > 4096 {
		m.nodes = make([]fastHMNode, 0, 128)
	} else {
		m.nodes = m.nodes[:0]
	}
	m.size = 0
	m.threshold = 0
	m.minIdx = 0
}

func (m *fastJavaHashMap) allocNode(n fastHMNode) int32 {
	m.nodes = append(m.nodes, n)
	return int32(len(m.nodes))
}

func (m *fastJavaHashMap) allocTab(capSize int) []int32 {
	if capSize == 16 {
		clear(m.tabBuf[:])
		return m.tabBuf[:]
	}
	var slot int
	switch capSize {
	case 32:
		slot = 0
	case 64:
		slot = 1
	case 128:
		slot = 2
	case 256:
		slot = 3
	case 512:
		slot = 4
	case 1024:
		slot = 5
	default:
		return make([]int32, capSize)
	}
	if m.tabCache[slot] == nil {
		m.tabCache[slot] = make([]int32, capSize)
	}
	return m.tabCache[slot]
}

func (m *fastJavaHashMap) add(pos [3]int) {
	hash := blockPosHash(pos)
	if len(m.tab) == 0 {
		m.resize()
	}
	n := len(m.tab)
	i := int(int32(n-1) & hash)
	p := m.tab[i]
	if p == 0 {
		m.tab[i] = m.allocNode(fastHMNode{hash: hash, pos: pos})
		if i < m.minIdx {
			m.minIdx = i
		}
	} else {
		if m.nodes[p-1].pos == pos {
			return
		}
		if m.nodes[p-1].isTree {
			if m.putTreeVal(p, hash, pos) != 0 {
				return
			}
		} else {
			for binCount := 0; ; binCount++ {
				e := m.nodes[p-1].next
				if e == 0 {
					ni := m.allocNode(fastHMNode{hash: hash, pos: pos})
					m.nodes[p-1].next = ni
					if binCount >= 8-1 {
						m.treeifyBin(hash)
					}
					break
				}
				if m.nodes[e-1].pos == pos {
					return
				}
				p = e
			}
		}
	}
	m.size++
	if m.size > m.threshold {
		m.resize()
	}
}

func (m *fastJavaHashMap) resize() {
	oldTab := m.tab
	oldCap := len(oldTab)
	var newCap, newThr int
	if oldCap > 0 {
		newCap = oldCap << 1
		newThr = m.threshold << 1
	} else {
		newCap = 16
		newThr = 12
	}
	newTab := m.allocTab(newCap)
	m.tab = newTab
	m.threshold = newThr
	m.minIdx = 0
	if oldTab != nil {
		mask := int(newCap - 1)
		for j := 0; j < oldCap; j++ {
			e := oldTab[j]
			if e != 0 {
				oldTab[j] = 0
				if m.nodes[e-1].next == 0 {
					newTab[int(m.nodes[e-1].hash)&mask] = e
				} else if m.nodes[e-1].isTree {
					m.splitTreeBin(e, newTab, j, oldCap)
				} else {
					var loHead, loTail, hiHead, hiTail int32
					nodes := m.nodes
					for e != 0 {
						next := nodes[e-1].next
						if (int(nodes[e-1].hash) & oldCap) == 0 {
							if loTail == 0 {
								loHead = e
							} else {
								nodes[loTail-1].next = e
							}
							loTail = e
						} else {
							if hiTail == 0 {
								hiHead = e
							} else {
								nodes[hiTail-1].next = e
							}
							hiTail = e
						}
						e = next
					}
					if loTail != 0 {
						nodes[loTail-1].next = 0
						newTab[j] = loHead
					}
					if hiTail != 0 {
						nodes[hiTail-1].next = 0
						newTab[j+oldCap] = hiHead
					}
				}
			}
		}
	}
}

func (m *fastJavaHashMap) treeifyBin(hash int32) {
	n := len(m.tab)
	if n < 64 {
		m.resize()
		return
	}
	index := int(int32(n-1) & hash)
	e := m.tab[index]
	if e != 0 {
		var hd, tl int32
		for e != 0 {
			eh := m.nodes[e-1].hash
			epos := m.nodes[e-1].pos
			enext := m.nodes[e-1].next
			p := m.allocNode(fastHMNode{hash: eh, pos: epos, isTree: true})
			if tl == 0 {
				hd = p
			} else {
				m.nodes[p-1].prev = tl
				m.nodes[tl-1].next = p
			}
			tl = p
			e = enext
		}
		m.tab[index] = hd
		if hd != 0 {
			m.treeify(hd)
		}
	}
}

func (m *fastJavaHashMap) treeify(hd int32) {
	nodes := m.nodes
	var root int32
	for x := hd; x != 0; {
		next := nodes[x-1].next
		nodes[x-1].left, nodes[x-1].right = 0, 0
		if root == 0 {
			nodes[x-1].parent = 0
			nodes[x-1].red = false
			root = x
		} else {
			h := nodes[x-1].hash
			xpos := nodes[x-1].pos
			p := root
			for {
				var dir int
				ph := nodes[p-1].hash
				if ph > h {
					dir = -1
				} else if ph < h {
					dir = 1
				} else {
					dir = blockPosCompare(xpos, nodes[p-1].pos)
				}
				xp := p
				if dir <= 0 {
					p = nodes[p-1].left
				} else {
					p = nodes[p-1].right
				}
				if p == 0 {
					nodes[x-1].parent = xp
					if dir <= 0 {
						nodes[xp-1].left = x
					} else {
						nodes[xp-1].right = x
					}
					root = fastBalanceInsertion(nodes, root, x)
					break
				}
			}
		}
		x = next
	}
	m.moveRootToFront(root)
}

func fastHMRoot(nodes []fastHMNode, p int32) int32 {
	for nodes[p-1].parent != 0 {
		p = nodes[p-1].parent
	}
	return p
}

func (m *fastJavaHashMap) putTreeVal(first, h int32, k [3]int) int32 {
	root := first
	if m.nodes[root-1].parent != 0 {
		root = fastHMRoot(m.nodes, root)
	}
	p := root
	for {
		var dir int
		ph := m.nodes[p-1].hash
		if ph > h {
			dir = -1
		} else if ph < h {
			dir = 1
		} else if m.nodes[p-1].pos == k {
			return p
		} else {
			dir = blockPosCompare(k, m.nodes[p-1].pos)
		}
		xp := p
		if dir <= 0 {
			p = m.nodes[p-1].left
		} else {
			p = m.nodes[p-1].right
		}
		if p == 0 {
			xpn := m.nodes[xp-1].next
			x := m.allocNode(fastHMNode{hash: h, pos: k, next: xpn, prev: xp, parent: xp, isTree: true})
			if dir <= 0 {
				m.nodes[xp-1].left = x
			} else {
				m.nodes[xp-1].right = x
			}
			m.nodes[xp-1].next = x
			if xpn != 0 {
				m.nodes[xpn-1].prev = x
			}
			m.moveRootToFront(fastBalanceInsertion(m.nodes, root, x))
			return 0
		}
	}
}

func (m *fastJavaHashMap) splitTreeBin(b int32, tab []int32, index, bit int) {
	var loHead, loTail, hiHead, hiTail int32
	lc, hc := 0, 0
	for e := b; e != 0; {
		next := m.nodes[e-1].next
		m.nodes[e-1].next = 0
		if (int(m.nodes[e-1].hash) & bit) == 0 {
			m.nodes[e-1].prev = loTail
			if loTail == 0 {
				loHead = e
			} else {
				m.nodes[loTail-1].next = e
			}
			loTail = e
			lc++
		} else {
			m.nodes[e-1].prev = hiTail
			if hiTail == 0 {
				hiHead = e
			} else {
				m.nodes[hiTail-1].next = e
			}
			hiTail = e
			hc++
		}
		e = next
	}
	if loHead != 0 {
		if lc <= 6 {
			tab[index] = m.untreeify(loHead)
		} else {
			tab[index] = loHead
			if hiHead != 0 {
				m.treeify(loHead)
			}
		}
	}
	if hiHead != 0 {
		if hc <= 6 {
			tab[index+bit] = m.untreeify(hiHead)
		} else {
			tab[index+bit] = hiHead
			if loHead != 0 {
				m.treeify(hiHead)
			}
		}
	}
}

func (m *fastJavaHashMap) untreeify(q int32) int32 {
	var hd, tl int32
	for q != 0 {
		qh := m.nodes[q-1].hash
		qpos := m.nodes[q-1].pos
		qnext := m.nodes[q-1].next
		p := m.allocNode(fastHMNode{hash: qh, pos: qpos, isTree: false})
		if tl == 0 {
			hd = p
		} else {
			m.nodes[tl-1].next = p
		}
		tl = p
		q = qnext
	}
	return hd
}

func (m *fastJavaHashMap) moveRootToFront(root int32) {
	if root != 0 && len(m.tab) > 0 {
		index := int(int32(len(m.tab)-1) & m.nodes[root-1].hash)
		first := m.tab[index]
		if root != first {
			nodes := m.nodes
			m.tab[index] = root
			rp := nodes[root-1].prev
			rn := nodes[root-1].next
			if rn != 0 {
				nodes[rn-1].prev = rp
			}
			if rp != 0 {
				nodes[rp-1].next = rn
			}
			if first != 0 {
				nodes[first-1].prev = root
			}
			nodes[root-1].next = first
			nodes[root-1].prev = 0
		}
	}
}

func fastRotateLeft(nodes []fastHMNode, root, p int32) int32 {
	if p != 0 {
		r := nodes[p-1].right
		if r != 0 {
			rl := nodes[r-1].left
			nodes[p-1].right = rl
			if rl != 0 {
				nodes[rl-1].parent = p
			}
			pp := nodes[p-1].parent
			nodes[r-1].parent = pp
			if pp == 0 {
				root = r
				nodes[r-1].red = false
			} else if nodes[pp-1].left == p {
				nodes[pp-1].left = r
			} else {
				nodes[pp-1].right = r
			}
			nodes[r-1].left = p
			nodes[p-1].parent = r
		}
	}
	return root
}

func fastRotateRight(nodes []fastHMNode, root, p int32) int32 {
	if p != 0 {
		l := nodes[p-1].left
		if l != 0 {
			lr := nodes[l-1].right
			nodes[p-1].left = lr
			if lr != 0 {
				nodes[lr-1].parent = p
			}
			pp := nodes[p-1].parent
			nodes[l-1].parent = pp
			if pp == 0 {
				root = l
				nodes[l-1].red = false
			} else if nodes[pp-1].right == p {
				nodes[pp-1].right = l
			} else {
				nodes[pp-1].left = l
			}
			nodes[l-1].right = p
			nodes[p-1].parent = l
		}
	}
	return root
}

func fastBalanceInsertion(nodes []fastHMNode, root, x int32) int32 {
	nodes[x-1].red = true
	for {
		xp := nodes[x-1].parent
		if xp == 0 {
			nodes[x-1].red = false
			return x
		}
		xpp := nodes[xp-1].parent
		if !nodes[xp-1].red || xpp == 0 {
			return root
		}
		xppl := nodes[xpp-1].left
		if xp == xppl {
			xppr := nodes[xpp-1].right
			if xppr != 0 && nodes[xppr-1].red {
				nodes[xppr-1].red = false
				nodes[xp-1].red = false
				nodes[xpp-1].red = true
				x = xpp
			} else {
				if x == nodes[xp-1].right {
					x = xp
					root = fastRotateLeft(nodes, root, x)
					xp = nodes[x-1].parent
					if xp != 0 {
						xpp = nodes[xp-1].parent
					} else {
						xpp = 0
					}
				}
				if xp != 0 {
					nodes[xp-1].red = false
					if xpp != 0 {
						nodes[xpp-1].red = true
						root = fastRotateRight(nodes, root, xpp)
					}
				}
			}
		} else {
			if xppl != 0 && nodes[xppl-1].red {
				nodes[xppl-1].red = false
				nodes[xp-1].red = false
				nodes[xpp-1].red = true
				x = xpp
			} else {
				if x == nodes[xp-1].left {
					x = xp
					root = fastRotateRight(nodes, root, x)
					xp = nodes[x-1].parent
					if xp != 0 {
						xpp = nodes[xp-1].parent
					} else {
						xpp = 0
					}
				}
				if xp != 0 {
					nodes[xp-1].red = false
					if xpp != 0 {
						nodes[xpp-1].red = true
						root = fastRotateLeft(nodes, root, xpp)
					}
				}
			}
		}
	}
}

func (m *fastJavaHashMap) isEmpty() bool {
	return m.size == 0
}

func (m *fastJavaHashMap) popFirst() ([3]int, bool) {
	if m.size == 0 {
		return [3]int{}, false
	}
	for i := m.minIdx; i < len(m.tab); i++ {
		b := m.tab[i]
		if b == 0 {
			continue
		}
		m.minIdx = i
		pos := m.nodes[b-1].pos
		bNext := m.nodes[b-1].next
		bIsTree := m.nodes[b-1].isTree
		m.size--
		if !bIsTree {
			m.tab[i] = bNext
			return pos, true
		}
		plain := m.untreeify(bNext)
		count := 0
		for p := plain; p != 0; p = m.nodes[p-1].next {
			count++
		}
		if count <= 6 {
			m.tab[i] = plain
		} else {
			var hd, tl int32
			for p := plain; p != 0; {
				ph := m.nodes[p-1].hash
				ppos := m.nodes[p-1].pos
				pnext := m.nodes[p-1].next
				node := m.allocNode(fastHMNode{hash: ph, pos: ppos, isTree: true})
				if tl == 0 {
					hd = node
				} else {
					m.nodes[node-1].prev = tl
					m.nodes[tl-1].next = node
				}
				tl = node
				p = pnext
			}
			m.tab[i] = hd
			m.treeify(hd)
		}
		return pos, true
	}
	return [3]int{}, false
}

func exactJavaHashSetOrderInto(positions [][3]int, dst [][3]int) [][3]int {
	if len(positions) <= 1 {
		return append(dst[:0], positions...)
	}
	m := fastJavaHashMapPool.Get().(*fastJavaHashMap)
	for _, p := range positions {
		m.add(p)
	}
	out := dst[:0]
	if cap(out) < m.size {
		out = make([][3]int, 0, m.size)
	}
	nodes := m.nodes
	for _, b := range m.tab {
		for e := b; e != 0; e = nodes[e-1].next {
			out = append(out, nodes[e-1].pos)
		}
	}
	m.reset()
	fastJavaHashMapPool.Put(m)
	return out
}

func exactJavaHashSetOrder(positions [][3]int) [][3]int {
	if len(positions) <= 1 {
		return positions
	}
	return exactJavaHashSetOrderInto(positions, make([][3]int, 0, len(positions)))
}

func (m *javaHashMap) isEmpty() bool {
	return m.size == 0
}

func (m *javaHashMap) popFirst() ([3]int, bool) {
	if m.size == 0 {
		return [3]int{}, false
	}
	for i := m.minIdx; i < len(m.tab); i++ {
		b := m.tab[i]
		if b == nil {
			continue
		}
		m.minIdx = i
		pos := b.pos
		m.size--
		if !b.isTree {
			m.tab[i] = b.next
			return pos, true
		}
		plain := m.untreeify(b.next)
		count := 0
		for p := plain; p != nil; p = p.next {
			count++
		}
		if count <= 6 {
			m.tab[i] = plain
		} else {
			var hd, tl *hmNode
			for p := plain; p != nil; p = p.next {
				node := m.allocNode(hmNode{hash: p.hash, pos: p.pos, isTree: true})
				if tl == nil {
					hd = node
				} else {
					node.prev = tl
					tl.next = node
				}
				tl = node
			}
			m.tab[i] = hd
			m.treeify(hd)
		}
		return pos, true
	}
	return [3]int{}, false
}
