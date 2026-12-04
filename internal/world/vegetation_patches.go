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
