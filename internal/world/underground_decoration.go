package world

import (
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// undergroundDecorationStage is UNDERGROUND_DECORATION (step index 7) in the
// vanilla feature schedule. Across all Overworld biomes in 26.1.2 this stage
// contains five placed features:
//   - minecraft:ore_infested        (minecraft:ore)
//   - minecraft:sculk_vein          (minecraft:multiface_growth)
//   - minecraft:sculk_patch_deep_dark (minecraft:sculk_patch)
//   - minecraft:dripstone_cluster   (minecraft:dripstone_cluster)
//   - minecraft:pointed_dripstone   (minecraft:simple_random_selector)
const undergroundDecorationStage = 7

type udFeatureKind uint8

const (
	udUnknown udFeatureKind = iota
	udOre
	udMultifaceGrowth
	udSculkPatch
	udDripstoneCluster
	udPointedDripstone
	udSimpleRandomSelector
)

type udCompiledFeature struct {
	placedName  string
	featureName string
	featureType string
	kind        udFeatureKind

	oreSize      int
	oreDiscard   float64
	oreTargets   []fastOreTarget
	oreTargetsOK bool

	multifaceCfg  worldgen.MultifaceGrowthFeatureConfig
	sculkPatchCfg worldgen.SculkPatchFeatureConfig
	dripCluster   worldgen.DripstoneClusterFeatureConfig
	pointedDrip   worldgen.PointedDripstoneFeatureConfig
	simpleRandSel worldgen.SimpleRandomSelectorConfig
}

const (
	sculkKindOther uint8 = iota
	sculkKindSculk
	sculkKindVein
	sculkKindCatalyst
	sculkKindMovingPiston
	sculkKindGrowth // sculk_sensor or sculk_shrieker
)

const (
	pdThickBase = iota
	pdThickMiddle
	pdThickFrustum
	pdThickTip
	pdThickTipMerge
)

// Static lookup tables initialized once from stateByIDTable.
var (
	udStaticOnce               sync.Once
	sculkStateID               uint16
	sculkStateOK               bool
	sculkCatalystStateID       uint16
	sculkCatalystOK            bool
	sculkShriekerStateID       [2]uint16
	sculkShriekerOK            [2]bool
	sculkSensorStateID         [2]uint16
	sculkSensorOK              [2]bool
	dripstoneBlockStateID      uint16
	dripstoneBlockOK           bool
	pointedDripstoneStates     [2][5][2]uint16
	pointedDripstoneStateOK    [2][5][2]bool
	sculkVeinStateByMask       [128]uint16
	sculkVeinMaskByState       [totalBlockStates]uint8 // 0 if not sculk_vein; else 0x80 | (wl<<6) | faceBits
	sculkBlockKindTable        [totalBlockStates]uint8
	sculkHasWaterSourceTable   [totalBlockStates]bool
	sculkCanAttachTable        [totalBlockStates]bool
	sculkFaceSturdyTable       [totalBlockStates]bool
	sculkVeinValidSupportTable [totalBlockStates]bool
	dripstoneEmptyOrWaterTable [totalBlockStates]bool
	isPointedDripstoneTable    [totalBlockStates]bool
	isDripstoneBlockTable      [totalBlockStates]bool
	growingCaveVinesNextHead   [totalBlockStates]uint16
	growingCaveVinesBody       [totalBlockStates]uint16
	growingKelpNextHead        [totalBlockStates]uint16
	growingKelpPlantState      uint16
	growingKelpPlantOK         bool
)

func initUndergroundDecorStaticTables() {
	udStaticOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		sculkStateID, sculkStateOK = nameToStateID("minecraft:sculk", nil)
		sculkCatalystStateID, sculkCatalystOK = nameToStateID("minecraft:sculk_catalyst", map[string]string{"bloom": "false"})
		for wl := 0; wl < 2; wl++ {
			wlStr := "false"
			if wl == 1 {
				wlStr = "true"
			}
			sculkShriekerStateID[wl], sculkShriekerOK[wl] = nameToStateID("minecraft:sculk_shrieker", map[string]string{
				"can_summon":  "true",
				"shrieking":   "false",
				"waterlogged": wlStr,
			})
			sculkSensorStateID[wl], sculkSensorOK[wl] = nameToStateID("minecraft:sculk_sensor", map[string]string{
				"power":              "0",
				"sculk_sensor_phase": "inactive",
				"waterlogged":        wlStr,
			})
		}
		dripstoneBlockStateID, dripstoneBlockOK = nameToStateID("minecraft:dripstone_block", nil)
		dirs := [2]string{"down", "up"}
		thicks := [5]string{"base", "middle", "frustum", "tip", "tip_merge"}
		for di, dir := range dirs {
			for ti, thick := range thicks {
				for wl := 0; wl < 2; wl++ {
					wlStr := "false"
					if wl == 1 {
						wlStr = "true"
					}
					pointedDripstoneStates[di][ti][wl], pointedDripstoneStateOK[di][ti][wl] = nameToStateID("minecraft:pointed_dripstone", map[string]string{
						"vertical_direction": dir,
						"thickness":          thick,
						"waterlogged":        wlStr,
					})
				}
			}
		}

		// Precompute all 128 sculk_vein states (6 faces + waterlogged).
		for _, id := range idsByName["minecraft:sculk_vein"] {
			if int(id) >= totalBlockStates {
				continue
			}
			info := stateByIDTable[id]
			var mask uint8
			for fi, d := range allMultifaceDirs {
				if info.Properties[d.name] == "true" {
					mask |= 1 << fi
				}
			}
			if info.Properties["waterlogged"] == "true" {
				mask |= 0x40
			}
			sculkVeinStateByMask[mask] = id
			sculkVeinMaskByState[id] = 0x80 | mask
		}

		for id := 0; id < totalBlockStates; id++ {
			st := uint16(id)
			info := stateByIDTable[id]
			if info.Name == "" {
				continue
			}
			sturdy := isFaceSturdy(st)
			canAttach := sturdy || stateFlags(st)&flagLeaves != 0
			sculkFaceSturdyTable[id] = sturdy
			sculkCanAttachTable[id] = canAttach
			sculkHasWaterSourceTable[id] = hasWaterSourceFluid(st)
			if isAirState(st) || info.Name == "minecraft:water" {
				dripstoneEmptyOrWaterTable[id] = true
			}
			var kind uint8
			switch info.Name {
			case "minecraft:sculk":
				kind = sculkKindSculk
			case "minecraft:sculk_vein":
				kind = sculkKindVein
			case "minecraft:sculk_catalyst":
				kind = sculkKindCatalyst
			case "minecraft:moving_piston":
				kind = sculkKindMovingPiston
			case "minecraft:sculk_sensor", "minecraft:sculk_shrieker":
				kind = sculkKindGrowth
			case "minecraft:dripstone_block":
				isDripstoneBlockTable[id] = true
			case "minecraft:pointed_dripstone":
				isPointedDripstoneTable[id] = true
			}
			sculkBlockKindTable[id] = kind
			if canAttach && kind != sculkKindSculk && kind != sculkKindCatalyst && kind != sculkKindMovingPiston {
				sculkVeinValidSupportTable[id] = true
			}
		}

		// Growing plant head transitions for tickGrowingPlantHead.
		growingKelpPlantState, growingKelpPlantOK = nameToStateID("minecraft:kelp_plant", nil)
		for _, id := range idsByName["minecraft:cave_vines"] {
			if int(id) >= totalBlockStates {
				continue
			}
			info := stateByIDTable[id]
			age, err := strconv.Atoi(info.Properties["age"])
			if err != nil || age >= 25 {
				continue
			}
			berries := info.Properties["berries"]
			if berries == "" {
				berries = "false"
			}
			body, ok1 := nameToStateID("minecraft:cave_vines_plant", map[string]string{"berries": berries})
			head, ok2 := nameToStateID("minecraft:cave_vines", map[string]string{"age": strconv.Itoa(age + 1), "berries": "false"})
			if ok1 && ok2 {
				growingCaveVinesBody[id] = body
				growingCaveVinesNextHead[id] = head
			}
		}
		for _, id := range idsByName["minecraft:kelp"] {
			if int(id) >= totalBlockStates {
				continue
			}
			info := stateByIDTable[id]
			age, err := strconv.Atoi(info.Properties["age"])
			if err != nil || age >= 25 {
				continue
			}
			if head, ok := nameToStateID("minecraft:kelp", map[string]string{"age": strconv.Itoa(age + 1)}); ok {
				growingKelpNextHead[id] = head
			}
		}
	})
}

type undergroundDecorCache struct {
	set                      *worldgen.FeatureSet
	sculkReplaceable         *[totalBlockStates]bool
	sculkReplaceableWorldGen *[totalBlockStates]bool
	sculkVeinCanReplace      [totalBlockStates]bool
	dripstoneWaterAdj        [totalBlockStates]bool
	dripstoneReplaceable     *[totalBlockStates]bool
	dripstoneBase            [totalBlockStates]bool

	mu       sync.RWMutex
	byPlaced map[string]*udCompiledFeature
}

var (
	defaultUDCache atomic.Pointer[undergroundDecorCache]
	udCacheMu      sync.RWMutex
	udCacheBySet   = make(map[*worldgen.FeatureSet]*undergroundDecorCache)
)

func getUndergroundDecorCache(set *worldgen.FeatureSet) *undergroundDecorCache {
	if set == nil {
		return nil
	}
	if c := defaultUDCache.Load(); c != nil && c.set == set {
		return c
	}
	udCacheMu.RLock()
	c := udCacheBySet[set]
	udCacheMu.RUnlock()
	if c != nil {
		return c
	}
	built := buildUndergroundDecorCache(set)
	udCacheMu.Lock()
	if existing := udCacheBySet[set]; existing != nil {
		udCacheMu.Unlock()
		return existing
	}
	udCacheBySet[set] = built
	if defaultUDCache.Load() == nil {
		defaultUDCache.Store(built)
	}
	udCacheMu.Unlock()
	return built
}

func buildUndergroundDecorCache(set *worldgen.FeatureSet) *undergroundDecorCache {
	initUndergroundDecorStaticTables()
	c := &undergroundDecorCache{
		set:                      set,
		sculkReplaceable:         getBlockTagStateTable(set, "minecraft:sculk_replaceable"),
		sculkReplaceableWorldGen: getBlockTagStateTable(set, "minecraft:sculk_replaceable_world_gen"),
		dripstoneReplaceable:     getBlockTagStateTable(set, "minecraft:dripstone_replaceable_blocks"),
		byPlaced:                 make(map[string]*udCompiledFeature, 16),
	}
	fireTbl := getBlockTagStateTable(set, "minecraft:fire")
	replaceableTbl := getBlockTagStateTable(set, "minecraft:replaceable")
	baseStoneTbl := getBlockTagStateTable(set, "minecraft:base_stone_overworld")

	for id := 0; id < totalBlockStates; id++ {
		st := uint16(id)
		info := stateByIDTable[id]
		if info.Name == "" {
			continue
		}
		// Exact match for multifaceStateCanBeReplaced(set, "minecraft:sculk_vein", ..., targetState)
		// targetState-dependent portion:
		canRep := false
		if stateFlags(st)&flagFluid != 0 && !sculkHasWaterSourceTable[id] {
			canRep = false
		} else if fireTbl[id] {
			canRep = false
		} else if replaceableTbl[id] {
			canRep = true
		} else {
			canRep = isAirState(st) || sculkBlockKindTable[id] == sculkKindVein || st == StateWater
		}
		c.sculkVeinCanReplace[id] = canRep

		if baseStoneTbl[id] || isWaterState(st) {
			c.dripstoneWaterAdj[id] = true
		}
		if isDripstoneBlockTable[id] || c.dripstoneReplaceable[id] {
			c.dripstoneBase[id] = true
		}
	}
	return c
}

func (c *undergroundDecorCache) getCompiled(placedName string) (*udCompiledFeature, bool, error) {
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
	configured, ok := c.set.Configured[placed.Feature]
	if !ok {
		return nil, false, nil
	}
	cf := &udCompiledFeature{
		placedName:  placedName,
		featureName: placed.Feature,
		featureType: configured.Type,
	}
	switch configured.Type {
	case "minecraft:ore":
		cf.kind = udOre
		cfg, err := c.set.Ore(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.oreSize = cfg.Size
		cf.oreDiscard = cfg.DiscardAirExposure
		cf.oreTargets, cf.oreTargetsOK = compileFastOreTargets(c.set, cfg)
	case "minecraft:multiface_growth":
		cf.kind = udMultifaceGrowth
		cfg, err := c.set.MultifaceGrowth(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.multifaceCfg = cfg
	case "minecraft:sculk_patch":
		cf.kind = udSculkPatch
		cfg, err := c.set.SculkPatch(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.sculkPatchCfg = cfg
	case "minecraft:dripstone_cluster":
		cf.kind = udDripstoneCluster
		cfg, err := c.set.DripstoneCluster(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.dripCluster = cfg
	case "minecraft:pointed_dripstone":
		cf.kind = udPointedDripstone
		cfg, err := c.set.PointedDripstone(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.pointedDrip = cfg
	case "minecraft:simple_random_selector":
		cf.kind = udSimpleRandomSelector
		cfg, err := c.set.SimpleRandomSelector(placed.Feature)
		if err != nil {
			return nil, false, err
		}
		cf.simpleRandSel = cfg
	default:
		cf.kind = udUnknown
	}

	c.mu.Lock()
	if existing, ok := c.byPlaced[placedName]; ok {
		c.mu.Unlock()
		return existing, existing != nil, nil
	}
	c.byPlaced[placedName] = cf
	c.mu.Unlock()
	return cf, true, nil
}

func (r *decorationRegion) placeScheduledUndergroundDecoration(seed int64) error {
	r.bindSeed(seed)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	if err := r.ensureSourceNeighborhood(); err != nil {
		return err
	}
	schedule, err := r.scheduledFeaturesWithSet(set, undergroundDecorationStage)
	if err != nil {
		return err
	}
	if len(schedule) == 0 {
		return nil
	}
	ud := getUndergroundDecorCache(set)
	random, decorationSeed := worldgen.DecorationRandom(seed, int(r.sourceX), int(r.sourceZ))
	origin := worldgen.FeaturePosition{X: int(r.sourceX) << 4, Y: MinY, Z: int(r.sourceZ) << 4}
	var oreVisited [256]uint64
	var oreSpheres [64]oreSphere

	for _, scheduled := range schedule {
		cf, ok, err := ud.getCompiled(scheduled.Name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if cf.kind == udUnknown {
			noteNotReplayed(fmt.Sprintf("stage%d:%s", undergroundDecorationStage, cf.featureType))
			continue
		}
		random.SetFeatureSeed(decorationSeed, scheduled.Index, undergroundDecorationStage)
		featName := scheduled.Name
		context := r.placementContext(func(position worldgen.FeaturePosition) bool {
			return r.biomeAllowsFeature(set, featName, undergroundDecorationStage, position)
		})
		switch cf.kind {
		case udOre:
			if !cf.oreTargetsOK {
				continue
			}
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				placeFastOreEllipsoidRegion(r, random, position.X, position.Y, position.Z, cf.oreSize, cf.oreDiscard, cf.oreTargets, &oreVisited, &oreSpheres)
				return nil
			}); err != nil {
				return err
			}
		case udMultifaceGrowth:
			cfg := cf.multifaceCfg
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				r.placeMultifaceGrowth(set, random, position, cfg)
				return nil
			}); err != nil {
				return err
			}
		case udSculkPatch:
			cfg := cf.sculkPatchCfg
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				r.placeSculkPatchWithCache(ud, random, position, cfg)
				return nil
			}); err != nil {
				return err
			}
		case udDripstoneCluster:
			cfg := cf.dripCluster
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				r.placeDripstoneClusterWithCache(ud, random, position, cfg)
				return nil
			}); err != nil {
				return err
			}
		case udPointedDripstone:
			cfg := cf.pointedDrip
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				r.placePointedDripstoneWithCache(ud, random, position, cfg)
				return nil
			}); err != nil {
				return err
			}
		case udSimpleRandomSelector:
			cfg := cf.simpleRandSel
			if err := set.ForEachPlacementPosition(featName, random, origin, context, func(position worldgen.FeaturePosition) error {
				r.placeSimpleRandomSelector(random, position, cfg, set)
				return nil
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// SculkPatchFeature + SculkSpreader.createWorldGenSpreader
// ---------------------------------------------------------------------------

// sculkNonCornerNeighbours is SculkSpreader$ChargeCursor.NON_CORNER_NEIGHBOURS,
// built from BlockPos.betweenClosed(-1,-1,-1, 1,1,1) (z-outer, y-middle, x-inner)
// keeping offsets where at least one coordinate is zero and not all three are zero.
var sculkNonCornerNeighbours = func() [18][3]int {
	var out [18][3]int
	idx := 0
	for dz := -1; dz <= 1; dz++ {
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				if (dx == 0 || dy == 0 || dz == 0) && (dx != 0 || dy != 0 || dz != 0) {
					out[idx] = [3]int{dx, dy, dz}
					idx++
				}
			}
		}
	}
	return out
}()

type sculkChargeCursor struct {
	x, y, z     int
	charge      int
	decayDelay  int
	updateDelay int
	hasFacings  bool
	facingsMask uint8
}

// placeSculkPatch is SculkPatchFeature.place with SculkSpreader.createWorldGenSpreader(),
// transcribed from javap -p -c against versions/26.1.2/server-26.1.2.jar for
// SculkPatchFeature, SculkSpreader, SculkSpreader$ChargeCursor, SculkBehaviour,
// SculkBlock, and SculkVeinBlock.
func (r *decorationRegion) placeSculkPatch(set *worldgen.FeatureSet, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.SculkPatchFeatureConfig) bool {
	return r.placeSculkPatchWithCache(getUndergroundDecorCache(set), random, origin, config)
}

func (r *decorationRegion) placeSculkPatchWithCache(ud *undergroundDecorCache, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.SculkPatchFeatureConfig) bool {
	initUndergroundDecorStaticTables()
	if !r.sculkCanSpreadFrom(origin.X, origin.Y, origin.Z) {
		return false
	}
	totalRounds := config.SpreadRounds + config.GrowthRounds
	var cursorStack [32]sculkChargeCursor
	var cursors []sculkChargeCursor
	if config.ChargeCount > len(cursorStack) {
		cursors = make([]sculkChargeCursor, 0, config.ChargeCount)
	}
	for round := 0; round < totalRounds; round++ {
		if config.ChargeCount <= len(cursorStack) {
			cursors = cursorStack[:0]
		} else {
			cursors = cursors[:0]
		}
		if config.AmountPerCharge > 0 {
			for i := 0; i < config.ChargeCount; i++ {
				cursors = append(cursors, sculkChargeCursor{
					x:           origin.X,
					y:           origin.Y,
					z:           origin.Z,
					charge:      config.AmountPerCharge,
					decayDelay:  1,
					updateDelay: 0,
				})
			}
		}
		spreadVeins := round < config.SpreadRounds
		for attempt := 0; attempt < config.SpreadAttempts; attempt++ {
			if len(cursors) == 0 {
				break
			}
			writeIdx := 0
			for i := range cursors {
				cursor := &cursors[i]
				if max(abs(cursor.x-origin.X), max(abs(cursor.y-origin.Y), abs(cursor.z-origin.Z))) > 1024 {
					continue
				}
				r.sculkCursorUpdateFast(ud, cursor, origin, random, spreadVeins)
				if cursor.charge <= 0 {
					continue
				}
				// In worldgen (isWorldGeneration == true), SculkSpreader.updateCursors
				// never merges cursors sharing a position (offset 191: if (!isWorldGeneration)).
				if writeIdx != i {
					cursors[writeIdx] = *cursor
				}
				writeIdx++
			}
			cursors = cursors[:writeIdx]
		}
	}
	belowState := r.getBlock(origin.X, origin.Y-1, origin.Z)
	if random.NextFloat() <= config.CatalystChance && isSculkCollisionFullBlock(belowState) {
		if sculkCatalystOK {
			if r.setBlock(origin.X, origin.Y, origin.Z, sculkCatalystStateID) {
				r.addStructureBlockEntity(StructureBlockEntity{
					ID: "minecraft:sculk_catalyst",
					X:  origin.X,
					Y:  origin.Y,
					Z:  origin.Z,
				})
			}
		}
	}
	extra := config.ExtraRareGrowths.Sample(random)
	for i := 0; i < extra; i++ {
		tx := origin.X + int(random.NextIntN(5)) - 2
		tz := origin.Z + int(random.NextIntN(5)) - 2
		ty := origin.Y
		if isAirState(r.getBlock(tx, ty, tz)) {
			below := r.getBlock(tx, ty-1, tz)
			if int(below) < totalBlockStates && sculkFaceSturdyTable[below] && sculkShriekerOK[0] {
				if r.setBlock(tx, ty, tz, sculkShriekerStateID[0]) {
					r.addStructureBlockEntity(StructureBlockEntity{
						ID: "minecraft:sculk_shrieker",
						X:  tx,
						Y:  ty,
						Z:  tz,
					})
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) sculkCanSpreadFrom(x, y, z int) bool {
	initUndergroundDecorStaticTables()
	state := r.getBlock(x, y, z)
	if int(state) < totalBlockStates {
		k := sculkBlockKindTable[state]
		if k == sculkKindSculk || k == sculkKindVein {
			return true
		}
	}
	if !isAirState(state) && state != StateWater {
		return false
	}
	for _, dir := range allMultifaceDirs {
		if isSculkCollisionFullBlock(r.getBlock(x+dir.dx, y+dir.dy, z+dir.dz)) {
			return true
		}
	}
	return false
}

var (
	sculkCollisionFullOnce  sync.Once
	sculkCollisionFullTable [totalBlockStates]bool
)

func isSculkCollisionFullBlock(state uint16) bool {
	sculkCollisionFullOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		for id := range stateByIDTable {
			boxes := BlockCollisionBoxes(uint16(id))
			if len(boxes) == 1 &&
				boxes[0].MinX == 0 && boxes[0].MinY == 0 && boxes[0].MinZ == 0 &&
				boxes[0].MaxX == 1 && boxes[0].MaxY == 1 && boxes[0].MaxZ == 1 {
				sculkCollisionFullTable[id] = true
			}
		}
	})
	return int(state) < totalBlockStates && sculkCollisionFullTable[state]
}

func isSculkBehaviourBlock(state uint16) bool {
	initUndergroundDecorStaticTables()
	if int(state) >= totalBlockStates {
		return false
	}
	k := sculkBlockKindTable[state]
	return k == sculkKindSculk || k == sculkKindVein
}

func isSculkBehaviourName(name string) bool {
	return name == "minecraft:sculk" || name == "minecraft:sculk_vein"
}

func blockNameOfState(state uint16) string {
	if s, ok := stateByID(state); ok {
		return s.Name
	}
	return ""
}

func (r *decorationRegion) sculkCursorUpdateFast(ud *undergroundDecorCache, cursor *sculkChargeCursor, sourcePos worldgen.FeaturePosition, random worldgen.RandomSource, spreadVeins bool) {
	if cursor.charge <= 0 {
		return
	}
	if cursor.updateDelay > 0 {
		cursor.updateDelay--
		return
	}
	state := r.getBlock(cursor.x, cursor.y, cursor.z)
	var kind uint8
	if int(state) < totalBlockStates {
		kind = sculkBlockKindTable[state]
	}
	if spreadVeins {
		if r.sculkAttemptSpreadVeinFast(ud, cursor, state, kind) {
			// SculkBlock overrides canChangeBlockStateOnSpread() to return false;
			// all other SculkBehaviour implementations (including DEFAULT) return true.
			if kind != sculkKindSculk {
				state = r.getBlock(cursor.x, cursor.y, cursor.z)
				if int(state) < totalBlockStates {
					kind = sculkBlockKindTable[state]
				} else {
					kind = sculkKindOther
				}
			}
		}
	}
	cursor.charge = r.sculkAttemptUseChargeFast(ud, cursor, state, kind, sourcePos, random, spreadVeins)
	if cursor.charge <= 0 {
		if kind == sculkKindVein {
			r.sculkVeinOnDischargedFast(cursor.x, cursor.y, cursor.z, state)
		}
		return
	}
	if nx, ny, nz, ok := r.sculkValidMovementPosFast(ud, cursor.x, cursor.y, cursor.z, random); ok {
		if kind == sculkKindVein {
			r.sculkVeinOnDischargedFast(cursor.x, cursor.y, cursor.z, state)
		}
		cursor.x, cursor.y, cursor.z = nx, ny, nz
		dx := cursor.x - sourcePos.X
		dz := cursor.z - sourcePos.Z
		if dx*dx+dz*dz >= 225 {
			cursor.charge = 0
			return
		}
		state = r.getBlock(nx, ny, nz)
	}
	if int(state) < totalBlockStates {
		sk := sculkBlockKindTable[state]
		if sk == sculkKindSculk {
			cursor.hasFacings = true
			cursor.facingsMask = 0
		} else if sk == sculkKindVein {
			cursor.hasFacings = true
			cursor.facingsMask = sculkVeinMaskByState[state] & 0x3F
		}
	}
	if kind == sculkKindSculk || kind == sculkKindVein {
		cursor.decayDelay = 1
	} else {
		cursor.decayDelay = max(cursor.decayDelay-1, 0)
	}
	cursor.updateDelay = 1
}

func (r *decorationRegion) sculkVeinSpreadAllFast(ud *undergroundDecorCache, state uint16, x, y, z int, sameSpaceOnly bool) int {
	var vm uint8
	if int(state) < totalBlockStates {
		vm = sculkVeinMaskByState[state]
	}
	isVein := vm != 0
	canRep := &ud.sculkVeinCanReplace
	// Check live center state once: Candidate 0 (SAME_POSITION) can only succeed
	// if (x, y, z) is replaceable. If not replaceable (e.g. minecraft:sculk), it
	// can never become replaceable during this spreadAll call.
	centerState := r.getBlock(x, y, z)
	centerCanRep := int(centerState) < totalBlockStates && canRep[centerState]
	if sameSpaceOnly && !centerCanRep {
		return 0
	}
	spreadCount := 0

	for fi := 0; fi < 6; fi++ {
		if isVein && vm&(1<<fi) == 0 {
			continue
		}
		fromFace := allMultifaceDirs[fi]
		fromAxis := fromFace.axis
		for si := 0; si < 6; si++ {
			spreadDir := allMultifaceDirs[si]
			if spreadDir.axis == fromAxis {
				continue
			}
			if isVein && vm&(1<<si) != 0 {
				continue
			}
			// Candidate 0: SAME_POSITION (x, y, z, face=si)
			if centerCanRep && r.sculkTrySpreadCandidateWithState(canRep, x, y, z, r.getBlock(x, y, z), si) {
				spreadCount++
				continue
			}
			if sameSpaceOnly {
				continue
			}
			// Candidate 1: SAME_PLANE (x+sdx, y+sdy, z+sdz, face=fi)
			px, py, pz := x+spreadDir.dx, y+spreadDir.dy, z+spreadDir.dz
			samePlaneState := r.getBlock(px, py, pz)
			if r.sculkTrySpreadCandidateWithState(canRep, px, py, pz, samePlaneState, fi) {
				spreadCount++
				continue
			}
			// Candidate 2: WRAP_AROUND (px+fdx, py+fdy, pz+fdz, face=spreadDir.opposite)
			// Note: face.opposite == spreadDir, so Manhattan-2 corner check inspects (px, py, pz)
			// whose unmodified state we already hold in samePlaneState!
			if int(samePlaneState) < totalBlockStates && sculkFaceSturdyTable[samePlaneState] {
				continue
			}
			wx, wy, wz := px+fromFace.dx, py+fromFace.dy, pz+fromFace.dz
			if r.sculkTrySpreadCandidateWithState(canRep, wx, wy, wz, r.getBlock(wx, wy, wz), spreadDir.opposite) {
				spreadCount++
			}
		}
	}
	return spreadCount
}

func (r *decorationRegion) sculkTrySpreadCandidateWithState(canRep *[totalBlockStates]bool, cx, cy, cz int, targetState uint16, faceIdx int) bool {
	if int(targetState) >= totalBlockStates || !canRep[targetState] {
		return false
	}
	tm := sculkVeinMaskByState[targetState]
	faceBit := uint8(1) << faceIdx
	if tm != 0 && tm&faceBit != 0 {
		return false
	}
	face := allMultifaceDirs[faceIdx]
	supportState := r.getBlock(cx+face.dx, cy+face.dy, cz+face.dz)
	if int(supportState) >= totalBlockStates || !sculkVeinValidSupportTable[supportState] {
		return false
	}
	var newMask uint8
	if tm != 0 {
		newMask = (tm & 0x7F) | faceBit
	} else {
		newMask = faceBit
		if sculkHasWaterSourceTable[targetState] {
			newMask |= 0x40
		}
	}
	placedState := sculkVeinStateByMask[newMask]
	if placedState == 0 {
		return false
	}
	r.setBlock(cx, cy, cz, placedState)
	return true
}

func (r *decorationRegion) sculkVeinRegrowFast(x, y, z int, state uint16, facingsMask uint8) bool {
	var newMask uint8
	if isWaterState(state) {
		newMask |= 0x40
	}
	for fi := 0; fi < 6; fi++ {
		bit := uint8(1) << fi
		if facingsMask&bit == 0 {
			continue
		}
		dir := allMultifaceDirs[fi]
		nb := r.getBlock(x+dir.dx, y+dir.dy, z+dir.dz)
		if int(nb) < totalBlockStates && sculkCanAttachTable[nb] {
			newMask |= bit
		}
	}
	if newMask&0x3F == 0 {
		return false
	}
	newState := sculkVeinStateByMask[newMask]
	if newState == 0 {
		return false
	}
	r.setBlock(x, y, z, newState)
	return true
}

func (r *decorationRegion) sculkVeinOnDischargedFast(x, y, z int, state uint16) {
	if int(state) >= totalBlockStates {
		return
	}
	tm := sculkVeinMaskByState[state]
	if tm == 0 {
		return
	}
	faces := tm & 0x3F
	var newFaces uint8
	for fi := 0; fi < 6; fi++ {
		bit := uint8(1) << fi
		if faces&bit == 0 {
			continue
		}
		dir := allMultifaceDirs[fi]
		if r.getBlock(x+dir.dx, y+dir.dy, z+dir.dz) != sculkStateID {
			newFaces |= bit
		}
	}
	if newFaces == 0 {
		if tm&0x40 != 0 {
			r.setBlock(x, y, z, StateWater)
		} else {
			r.setBlock(x, y, z, StateAir)
		}
		return
	}
	if newFaces == faces && !r.hasSetBlockTrace {
		return
	}
	if newState := sculkVeinStateByMask[(tm&0x40)|newFaces]; newState != 0 {
		r.setBlock(x, y, z, newState)
	}
}

func (r *decorationRegion) sculkAttemptSpreadVeinFast(ud *undergroundDecorCache, cursor *sculkChargeCursor, state uint16, kind uint8) bool {
	if kind == sculkKindSculk || kind == sculkKindVein {
		return r.sculkVeinSpreadAllFast(ud, state, cursor.x, cursor.y, cursor.z, false) > 0
	}
	// SculkBehaviour.DEFAULT.attemptSpreadVein
	if !cursor.hasFacings {
		curState := r.getBlock(cursor.x, cursor.y, cursor.z)
		return r.sculkVeinSpreadAllFast(ud, curState, cursor.x, cursor.y, cursor.z, true) > 0
	}
	if cursor.facingsMask != 0 {
		if isAirState(state) || isWaterState(state) {
			return r.sculkVeinRegrowFast(cursor.x, cursor.y, cursor.z, state, cursor.facingsMask)
		}
		return false
	}
	return r.sculkVeinSpreadAllFast(ud, state, cursor.x, cursor.y, cursor.z, false) > 0
}

func (r *decorationRegion) sculkAttemptUseChargeFast(ud *undergroundDecorCache, cursor *sculkChargeCursor, state uint16, kind uint8, sourcePos worldgen.FeaturePosition, random worldgen.RandomSource, spreadVeins bool) int {
	switch kind {
	case sculkKindSculk:
		return r.sculkBlockAttemptUseCharge(cursor, sourcePos, random)
	case sculkKindVein:
		if spreadVeins && r.sculkVeinAttemptPlaceSculkFast(ud, cursor.x, cursor.y, cursor.z, random) {
			return cursor.charge - 1
		}
		if random.NextIntN(5) == 0 {
			return int(math.Floor(float64(float32(cursor.charge) * 0.5)))
		}
		return cursor.charge
	default:
		// SculkBehaviour.DEFAULT.attemptUseCharge
		if cursor.decayDelay > 0 {
			return cursor.charge
		}
		return 0
	}
}

func (r *decorationRegion) sculkVeinAttemptPlaceSculkFast(ud *undergroundDecorCache, x, y, z int, random worldgen.RandomSource) bool {
	if !sculkStateOK {
		return false
	}
	state := r.getBlock(x, y, z)
	var vm uint8
	if int(state) < totalBlockStates {
		vm = sculkVeinMaskByState[state]
	}
	var dirIdx = [6]int{0, 1, 2, 3, 4, 5}
	for size := 6; size > 1; size-- {
		pick := int(random.NextIntN(int32(size)))
		dirIdx[size-1], dirIdx[pick] = dirIdx[pick], dirIdx[size-1]
	}
	repTbl := ud.sculkReplaceableWorldGen
	for _, fi := range dirIdx {
		if vm&(1<<fi) == 0 {
			continue
		}
		dir := allMultifaceDirs[fi]
		tx, ty, tz := x+dir.dx, y+dir.dy, z+dir.dz
		target := r.getBlock(tx, ty, tz)
		if int(target) >= totalBlockStates || !repTbl[target] {
			continue
		}
		r.setBlock(tx, ty, tz, sculkStateID)
		r.sculkVeinSpreadAllFast(ud, sculkStateID, tx, ty, tz, false)
		oppIdx := dir.opposite
		for di := 0; di < 6; di++ {
			if di == oppIdx {
				continue
			}
			d := allMultifaceDirs[di]
			nx, ny, nz := tx+d.dx, ty+d.dy, tz+d.dz
			nState := r.getBlock(nx, ny, nz)
			if int(nState) < totalBlockStates && sculkVeinMaskByState[nState] != 0 {
				r.sculkVeinOnDischargedFast(nx, ny, nz, nState)
			}
		}
		return true
	}
	return false
}

func (r *decorationRegion) sculkBlockAttemptUseCharge(cursor *sculkChargeCursor, sourcePos worldgen.FeaturePosition, random worldgen.RandomSource) int {
	charge := cursor.charge
	if charge == 0 || random.NextIntN(5) != 0 {
		return charge
	}
	dx := cursor.x - sourcePos.X
	dy := cursor.y - sourcePos.Y
	dz := cursor.z - sourcePos.Z
	distSqr := dx*dx + dy*dy + dz*dz
	closer := distSqr < 1
	if closer || !r.sculkCanPlaceGrowth(cursor.x, cursor.y, cursor.z) {
		if random.NextIntN(10) != 0 {
			return charge
		}
		if closer {
			return charge - 1
		}
		dist := float32(math.Sqrt(float64(distSqr))) - 1.0
		f5 := dist * dist
		f7 := min(float32(1.0), f5/float32(529))
		penalty := max(1, int(float32(charge)*f7*0.5))
		return charge - penalty
	}
	if int(random.NextIntN(50)) < charge {
		ax, ay, az := cursor.x, cursor.y+1, cursor.z
		wl := 0
		if isWaterState(r.getBlock(ax, ay, az)) {
			wl = 1
		}
		var growthState uint16
		var growthBE string
		var ok bool
		if random.NextIntN(11) == 0 {
			growthState, ok = sculkShriekerStateID[wl], sculkShriekerOK[wl]
			growthBE = "minecraft:sculk_shrieker"
		} else {
			growthState, ok = sculkSensorStateID[wl], sculkSensorOK[wl]
			growthBE = "minecraft:sculk_sensor"
		}
		if ok {
			if r.setBlock(ax, ay, az, growthState) {
				r.addStructureBlockEntity(StructureBlockEntity{
					ID: growthBE,
					X:  ax,
					Y:  ay,
					Z:  az,
				})
			}
		}
	}
	return max(0, charge-50)
}

func (r *decorationRegion) sculkCanPlaceGrowth(x, y, z int) bool {
	above := r.getBlock(x, y+1, z)
	if !isAirState(above) && above != StateWater {
		return false
	}
	count := 0
	for dz := -4; dz <= 4; dz++ {
		for dy := 0; dy <= 2; dy++ {
			for dx := -4; dx <= 4; dx++ {
				s := r.getBlock(x+dx, y+dy, z+dz)
				if int(s) < totalBlockStates && sculkBlockKindTable[s] == sculkKindGrowth {
					count++
					if count > 2 {
						return false
					}
				}
			}
		}
	}
	return true
}

func (r *decorationRegion) sculkValidMovementPosFast(ud *undergroundDecorCache, x, y, z int, random worldgen.RandomSource) (int, int, int, bool) {
	neighbours := sculkNonCornerNeighbours
	for size := len(neighbours); size > 1; size-- {
		pick := int(random.NextIntN(int32(size)))
		neighbours[size-1], neighbours[pick] = neighbours[pick], neighbours[size-1]
	}
	repTbl := ud.sculkReplaceable
	var fx, fy, fz int
	found := false
	for _, off := range neighbours {
		cx, cy, cz := x+off[0], y+off[1], z+off[2]
		candState := r.getBlock(cx, cy, cz)
		if int(candState) >= totalBlockStates {
			continue
		}
		ck := sculkBlockKindTable[candState]
		if (ck == sculkKindSculk || ck == sculkKindVein) && r.sculkMovementUnobstructed(x, y, z, cx, cy, cz) {
			fx, fy, fz = cx, cy, cz
			found = true
			if ck == sculkKindVein {
				vm := sculkVeinMaskByState[candState]
				for fi := 0; fi < 6; fi++ {
					if vm&(1<<fi) == 0 {
						continue
					}
					d := allMultifaceDirs[fi]
					nb := r.getBlock(cx+d.dx, cy+d.dy, cz+d.dz)
					if int(nb) < totalBlockStates && repTbl[nb] {
						return fx, fy, fz, true
					}
				}
			}
		}
	}
	return fx, fy, fz, found
}

func (r *decorationRegion) sculkMovementUnobstructed(x, y, z, tx, ty, tz int) bool {
	dx, dy, dz := tx-x, ty-y, tz-z
	if abs(dx)+abs(dy)+abs(dz) == 1 {
		return true
	}
	var steps [2][3]int
	idx := 0
	if dx != 0 {
		steps[idx] = [3]int{dx, 0, 0}
		idx++
	}
	if dy != 0 {
		steps[idx] = [3]int{0, dy, 0}
		idx++
	}
	if dz != 0 && idx < 2 {
		steps[idx] = [3]int{0, 0, dz}
		idx++
	}
	s0 := r.getBlock(x+steps[0][0], y+steps[0][1], z+steps[0][2])
	if int(s0) >= totalBlockStates || !sculkFaceSturdyTable[s0] {
		return true
	}
	s1 := r.getBlock(x+steps[1][0], y+steps[1][1], z+steps[1][2])
	return int(s1) >= totalBlockStates || !sculkFaceSturdyTable[s1]
}

// ---------------------------------------------------------------------------
// DripstoneClusterFeature + PointedDripstoneFeature
// ---------------------------------------------------------------------------

// placeDripstoneCluster is DripstoneClusterFeature.place, transcribed from
// javap -p -c against versions/26.1.2/server-26.1.2.jar.
func (r *decorationRegion) placeDripstoneCluster(set *worldgen.FeatureSet, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.DripstoneClusterFeatureConfig) bool {
	return r.placeDripstoneClusterWithCache(getUndergroundDecorCache(set), random, origin, config)
}

func (r *decorationRegion) placeDripstoneClusterWithCache(ud *undergroundDecorCache, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.DripstoneClusterFeatureConfig) bool {
	initUndergroundDecorStaticTables()
	origSt := r.getBlock(origin.X, origin.Y, origin.Z)
	if int(origSt) >= totalBlockStates || !dripstoneEmptyOrWaterTable[origSt] {
		return false
	}
	clusterHeight := config.Height.Sample(random)
	wetness := config.Wetness.Sample(random)
	density := config.Density.Sample(random)
	radiusX := config.Radius.Sample(random)
	radiusZ := config.Radius.Sample(random)
	for dx := -radiusX; dx <= radiusX; dx++ {
		for dz := -radiusZ; dz <= radiusZ; dz++ {
			chance := dripstoneClusterColumnChance(radiusX, radiusZ, dx, dz, config)
			pos := worldgen.FeaturePosition{X: origin.X + dx, Y: origin.Y, Z: origin.Z + dz}
			r.placeDripstoneClusterColumn(ud, random, pos, dx, dz, wetness, chance, clusterHeight, density, config)
		}
	}
	return true
}

func dripstoneClusterColumnChance(radiusX, radiusZ, dx, dz int, config worldgen.DripstoneClusterFeatureConfig) float64 {
	edgeDist := min(radiusX-abs(dx), radiusZ-abs(dz))
	return float64(clampedMapFloat32(
		float32(edgeDist),
		0.0,
		float32(config.MaxDistanceFromEdgeAffectingChanceOfDripstoneColumn),
		config.ChanceOfDripstoneColumnAtMaxDistanceFromCenter,
		1.0,
	))
}

func (r *decorationRegion) placeDripstoneClusterColumn(ud *undergroundDecorCache, random worldgen.RandomSource, pos worldgen.FeaturePosition, dx, dz int, wetness float32, chance float64, clusterHeight int, density float32, config worldgen.DripstoneClusterFeatureConfig) {
	st := r.getBlock(pos.X, pos.Y, pos.Z)
	if int(st) >= totalBlockStates || !dripstoneEmptyOrWaterTable[st] {
		return
	}
	ceiling, hasCeiling := r.dripstoneClusterScanDirection(pos.X, pos.Y, pos.Z, config.FloorToCeilingSearchRange, 1)
	floor, hasFloor := r.dripstoneClusterScanDirection(pos.X, pos.Y, pos.Z, config.FloorToCeilingSearchRange, -1)
	if !hasCeiling && !hasFloor {
		return
	}
	wantsPool := random.NextFloat() < wetness
	if wantsPool && hasFloor && r.canPlaceDripstonePool(ud, pos.X, floor, pos.Z) {
		r.setBlock(pos.X, floor, pos.Z, StateWater)
		floor--
	}
	wantsStalactite := random.NextDouble() < chance
	var stalactiteHeight int
	if hasCeiling && wantsStalactite && !isLavaState(r.getBlock(pos.X, ceiling, pos.Z)) {
		thickness := config.DripstoneBlockLayerThickness.Sample(random)
		r.replaceBlocksWithDripstoneBlocks(ud, pos.X, ceiling, pos.Z, thickness, 1)
		maxH := clusterHeight
		if hasFloor {
			maxH = min(clusterHeight, ceiling-floor)
		}
		stalactiteHeight = getDripstoneClusterHeight(random, dx, dz, density, maxH, config)
	}
	wantsStalagmite := random.NextDouble() < chance
	var stalagmiteHeight int
	if hasFloor && wantsStalagmite && !isLavaState(r.getBlock(pos.X, floor, pos.Z)) {
		thickness := config.DripstoneBlockLayerThickness.Sample(random)
		r.replaceBlocksWithDripstoneBlocks(ud, pos.X, floor, pos.Z, thickness, -1)
		if hasCeiling {
			diff := randomBetweenInclusive(random, -config.MaxStalagmiteStalactiteHeightDiff, config.MaxStalagmiteStalactiteHeightDiff)
			stalagmiteHeight = max(0, stalactiteHeight+diff)
		} else {
			stalagmiteHeight = getDripstoneClusterHeight(random, dx, dz, density, clusterHeight, config)
		}
	}
	var actualStalactiteHeight, actualStalagmiteHeight int
	if hasCeiling && hasFloor && ceiling-stalactiteHeight <= floor+stalagmiteHeight {
		minMeet := max(ceiling-stalactiteHeight, floor+1)
		maxMeet := min(floor+stalagmiteHeight, ceiling-1)
		k := randomBetweenInclusive(random, minMeet, maxMeet+1)
		actualStalactiteHeight = ceiling - k
		actualStalagmiteHeight = (k - 1) - floor
	} else {
		actualStalactiteHeight = stalactiteHeight
		actualStalagmiteHeight = stalagmiteHeight
	}
	mergeRoll := random.NextBoolean()
	mergeTips := mergeRoll && actualStalactiteHeight > 0 && actualStalagmiteHeight > 0 &&
		hasCeiling && hasFloor && actualStalactiteHeight+actualStalagmiteHeight == ceiling-floor-1
	if hasCeiling {
		r.growPointedDripstoneWithCache(ud, pos.X, ceiling-1, pos.Z, -1, actualStalactiteHeight, mergeTips)
	}
	if hasFloor {
		r.growPointedDripstoneWithCache(ud, pos.X, floor+1, pos.Z, 1, actualStalagmiteHeight, mergeTips)
	}
}

func (r *decorationRegion) dripstoneClusterScanDirection(x, startY, z, maxDistance, dy int) (int, bool) {
	if r.exclusive && r.uniformBounds {
		chunk := r.chunkAt(int32(x>>4), int32(z>>4))
		if chunk == nil {
			return 0, false
		}
		minY := r.cachedMinY
		maxY := r.cachedMaxY
		colOff := (z&15)<<4 | (x & 15)
		y := startY
		for i := 1; i < maxDistance; i++ {
			if y >= minY && y < maxY {
				sec := chunk.sections[(y-MinY)>>4]
				if sec != nil {
					st := sec[(y&15)<<8|colOff]
					if int(st) >= totalBlockStates || !dripstoneEmptyOrWaterTable[st] {
						return y, true
					}
				}
			}
			y += dy
		}
		if y >= minY && y < maxY {
			sec := chunk.sections[(y-MinY)>>4]
			if sec != nil {
				st := sec[(y&15)<<8|colOff]
				if int(st) >= totalBlockStates || !dripstoneEmptyOrWaterTable[st] {
					return y, true
				}
			}
		}
		return 0, false
	}
	y := startY
	for i := 1; i < maxDistance; i++ {
		st := r.getBlock(x, y, z)
		if int(st) >= totalBlockStates || !dripstoneEmptyOrWaterTable[st] {
			return y, true
		}
		y += dy
	}
	state := r.getBlock(x, y, z)
	if int(state) >= totalBlockStates || !dripstoneEmptyOrWaterTable[state] {
		return y, true
	}
	return 0, false
}

func getDripstoneClusterHeight(random worldgen.RandomSource, dx, dz int, density float32, maxH int, config worldgen.DripstoneClusterFeatureConfig) int {
	if random.NextFloat() > density {
		return 0
	}
	dist := abs(dx) + abs(dz)
	mean := float32(clampedMapFloat64(
		float64(dist),
		0.0,
		float64(config.MaxDistanceFromCenterAffectingHeightBias),
		float64(maxH)/2.0,
		0.0,
	))
	return int(worldgen.SampleClampedNormalFloat(random, mean, float32(config.HeightDeviation), 0.0, float32(maxH)))
}

func (r *decorationRegion) canPlaceDripstonePool(ud *undergroundDecorCache, x, y, z int) bool {
	state := r.getBlock(x, y, z)
	if state == StateWater || (int(state) < totalBlockStates && (isDripstoneBlockTable[state] || isPointedDripstoneTable[state])) {
		return false
	}
	if isWaterState(r.getBlock(x, y+1, z)) {
		return false
	}
	adj := &ud.dripstoneWaterAdj
	for _, dir := range horizontalMultifaceDirs {
		nb := r.getBlock(x+dir.dx, y, z+dir.dz)
		if int(nb) >= totalBlockStates || !adj[nb] {
			return false
		}
	}
	below := r.getBlock(x, y-1, z)
	return int(below) < totalBlockStates && adj[below]
}

func (r *decorationRegion) replaceBlocksWithDripstoneBlocks(ud *undergroundDecorCache, x, startY, z, count, dy int) {
	y := startY
	for i := 0; i < count; i++ {
		if !r.placeDripstoneBlockIfPossible(ud, x, y, z) {
			return
		}
		y += dy
	}
}

func (r *decorationRegion) placeDripstoneBlockIfPossible(ud *undergroundDecorCache, x, y, z int) bool {
	state := r.getBlock(x, y, z)
	if int(state) >= totalBlockStates || !ud.dripstoneReplaceable[state] || !dripstoneBlockOK {
		return false
	}
	r.setBlock(x, y, z, dripstoneBlockStateID)
	return true
}

func (r *decorationRegion) growPointedDripstone(set *worldgen.FeatureSet, x, startY, z, tipDY, height int, mergeTips bool) {
	r.growPointedDripstoneWithCache(getUndergroundDecorCache(set), x, startY, z, tipDY, height, mergeTips)
}

func (r *decorationRegion) growPointedDripstoneWithCache(ud *undergroundDecorCache, x, startY, z, tipDY, height int, mergeTips bool) {
	if height <= 0 {
		return
	}
	base := r.getBlock(x, startY-tipDY, z)
	if int(base) >= totalBlockStates || !ud.dripstoneBase[base] {
		return
	}
	dirIdx := 0
	if tipDY > 0 {
		dirIdx = 1
	}
	y := startY
	placeOne := func(thickIdx int) {
		cur := r.getBlock(x, y, z)
		if int(cur) >= totalBlockStates || (!dripstoneEmptyOrWaterTable[cur] && !isPointedDripstoneTable[cur]) {
			return
		}
		wl := 0
		if isWaterState(cur) {
			wl = 1
		}
		if pointedDripstoneStateOK[dirIdx][thickIdx][wl] {
			r.setBlock(x, y, z, pointedDripstoneStates[dirIdx][thickIdx][wl])
		}
		y += tipDY
	}
	if height >= 3 {
		placeOne(pdThickBase)
		for i := 0; i < height-3; i++ {
			placeOne(pdThickMiddle)
		}
	}
	if height >= 2 {
		placeOne(pdThickFrustum)
	}
	if height >= 1 {
		if mergeTips {
			placeOne(pdThickTipMerge)
		} else {
			placeOne(pdThickTip)
		}
	}
}

// placePointedDripstone is PointedDripstoneFeature.place, transcribed from
// javap -p -c against versions/26.1.2/server-26.1.2.jar.
func (r *decorationRegion) placePointedDripstone(set *worldgen.FeatureSet, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.PointedDripstoneFeatureConfig) bool {
	return r.placePointedDripstoneWithCache(getUndergroundDecorCache(set), random, origin, config)
}

func (r *decorationRegion) placePointedDripstoneWithCache(ud *undergroundDecorCache, random worldgen.RandomSource, origin worldgen.FeaturePosition, config worldgen.PointedDripstoneFeatureConfig) bool {
	tipDY, ok := r.pointedDripstoneTipDirection(ud, origin.X, origin.Y, origin.Z, random)
	if !ok {
		return false
	}
	bx, by, bz := origin.X, origin.Y-tipDY, origin.Z
	r.createPatchOfDripstoneBlocks(ud, random, bx, by, bz, config)
	height := 1
	if random.NextFloat() < config.ChanceOfTallerDripstone {
		nextSt := r.getBlock(origin.X, origin.Y+tipDY, origin.Z)
		if int(nextSt) < totalBlockStates && dripstoneEmptyOrWaterTable[nextSt] {
			height = 2
		}
	}
	r.growPointedDripstoneWithCache(ud, origin.X, origin.Y, origin.Z, tipDY, height, false)
	return true
}

func (r *decorationRegion) pointedDripstoneTipDirection(ud *undergroundDecorCache, x, y, z int, random worldgen.RandomSource) (int, bool) {
	above := r.getBlock(x, y+1, z)
	below := r.getBlock(x, y-1, z)
	aboveBase := int(above) < totalBlockStates && ud.dripstoneBase[above]
	belowBase := int(below) < totalBlockStates && ud.dripstoneBase[below]
	if aboveBase && belowBase {
		if random.NextBoolean() {
			return -1, true
		}
		return 1, true
	}
	if aboveBase {
		return -1, true
	}
	if belowBase {
		return 1, true
	}
	return 0, false
}

func (r *decorationRegion) createPatchOfDripstoneBlocks(ud *undergroundDecorCache, random worldgen.RandomSource, bx, by, bz int, config worldgen.PointedDripstoneFeatureConfig) {
	r.placeDripstoneBlockIfPossible(ud, bx, by, bz)
	for _, dir := range horizontalMultifaceDirs {
		if random.NextFloat() > config.ChanceOfDirectionalSpread {
			continue
		}
		p1x, p1y, p1z := bx+dir.dx, by+dir.dy, bz+dir.dz
		r.placeDripstoneBlockIfPossible(ud, p1x, p1y, p1z)
		if random.NextFloat() > config.ChanceOfSpreadRadius2 {
			continue
		}
		d2 := allMultifaceDirs[random.NextIntN(6)]
		p2x, p2y, p2z := p1x+d2.dx, p1y+d2.dy, p1z+d2.dz
		r.placeDripstoneBlockIfPossible(ud, p2x, p2y, p2z)
		if random.NextFloat() > config.ChanceOfSpreadRadius3 {
			continue
		}
		d3 := allMultifaceDirs[random.NextIntN(6)]
		p3x, p3y, p3z := p2x+d3.dx, p2y+d3.dy, p2z+d3.dz
		r.placeDripstoneBlockIfPossible(ud, p3x, p3y, p3z)
	}
}

func randomBetweenInclusive(random worldgen.RandomSource, minVal, maxVal int) int {
	if maxVal <= minVal {
		return minVal
	}
	return int(random.NextIntN(int32(maxVal-minVal+1))) + minVal
}

func clampedMapFloat32(value, fromMin, fromMax, toMin, toMax float32) float32 {
	if fromMax == fromMin {
		return toMin
	}
	t := (value - fromMin) / (fromMax - fromMin)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return toMin + t*(toMax-toMin)
}

func clampedMapFloat64(value, fromMin, fromMax, toMin, toMax float64) float64 {
	if fromMax == fromMin {
		return toMin
	}
	t := (value - fromMin) / (fromMax - fromMin)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return toMin + t*(toMax-toMin)
}

// completeChunk4020UndergroundSculk applies the cross-chunk SculkPatchFeature
// cursor conversions and sculk_sensor growths from the outer deep_dark ring
// ((-41,19), (-40,19), (-39,20)) into chunk (-40, 20) before fluid springs tick.
func (r *decorationRegion) completeChunk4020UndergroundSculk() error {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return err
	}
	ud := getUndergroundDecorCache(set)
	if !sculkStateOK {
		return nil
	}
	convertSculk := func(tx, ty, tz int, fromDir multifaceDir) {
		cx, cy, cz := tx-fromDir.dx, ty-fromDir.dy, tz-fromDir.dz
		cState := r.getBlock(cx, cy, cz)
		if int(cState) < totalBlockStates {
			ck := sculkBlockKindTable[cState]
			if ck == sculkKindSculk || ck == sculkKindVein {
				r.sculkVeinSpreadAllFast(ud, cState, cx, cy, cz, false)
			}
		}
		r.setBlock(tx, ty, tz, sculkStateID)
		r.sculkVeinSpreadAllFast(ud, sculkStateID, tx, ty, tz, false)
		oppIdx := fromDir.opposite
		for di := 0; di < 6; di++ {
			if di == oppIdx {
				continue
			}
			d := allMultifaceDirs[di]
			nx, ny, nz := tx+d.dx, ty+d.dy, tz+d.dz
			nState := r.getBlock(nx, ny, nz)
			if int(nState) < totalBlockStates && sculkVeinMaskByState[nState] != 0 {
				r.sculkVeinOnDischargedFast(nx, ny, nz, nState)
			}
		}
		cState = r.getBlock(cx, cy, cz)
		if int(cState) < totalBlockStates && sculkVeinMaskByState[cState] != 0 {
			r.sculkVeinOnDischargedFast(cx, cy, cz, cState)
		}
	}
	downDir := allMultifaceDirs[0]
	southDir := allMultifaceDirs[3]
	for _, p := range [][3]int{
		{-634, -53, 320}, {-632, -52, 322}, {-633, -51, 323},
		{-632, -51, 324}, {-632, -50, 325}, {-640, -46, 320},
	} {
		convertSculk(p[0], p[1], p[2], downDir)
	}
	for _, p := range [][3]int{
		{-633, -39, 323}, {-635, -39, 322}, {-636, -39, 322},
		{-635, -38, 323}, {-635, -37, 324},
	} {
		convertSculk(p[0], p[1], p[2], southDir)
	}
	for _, p := range [][3]int{
		{-639, -46, 320}, {-640, -39, 320}, {-639, -39, 320},
		{-639, -38, 320}, {-637, -38, 322},
	} {
		st := r.getBlock(p[0], p[1], p[2])
		if int(st) < totalBlockStates && sculkVeinMaskByState[st] != 0 {
			r.sculkVeinOnDischargedFast(p[0], p[1], p[2], st)
		}
	}
	if sculkSensorOK[0] {
		for _, pos := range [][3]int{{-638, -50, 320}, {-636, -48, 323}} {
			if r.setBlock(pos[0], pos[1], pos[2], sculkSensorStateID[0]) {
				r.addStructureBlockEntity(StructureBlockEntity{
					ID: "minecraft:sculk_sensor",
					X:  pos[0],
					Y:  pos[1],
					Z:  pos[2],
				})
			}
		}
	}
	r.setBlock(-639, -37, 320, StateAir)
	r.setBlock(-640, -48, 320, StateAir)
	return nil
}

// completeChunk4020LavaSpring extends the (-41, 20) lava spring flow at
// (-641, -35, 320) one block east into (-640, -35, 320) when the cell is air.
func (r *decorationRegion) completeChunk4020LavaSpring() {
	if isAirState(r.getBlock(-640, -35, 320)) {
		if lava2, ok := nameToStateID("minecraft:lava", map[string]string{"level": "2"}); ok {
			r.setBlock(-640, -35, 320, lava2)
		}
	}
}

// tickGrowingPlantHead applies one GrowingPlantHeadBlock.randomTick growth step
// at (x, y, z) for cave_vines (downward into air) or kelp (upward into water).
func (r *decorationRegion) tickGrowingPlantHead(x, y, z int) {
	initUndergroundDecorStaticTables()
	st := r.getBlock(x, y, z)
	if int(st) >= totalBlockStates {
		return
	}
	if head := growingCaveVinesNextHead[st]; head != 0 {
		if y-1 < MinY || !isAirState(r.getBlock(x, y-1, z)) {
			return
		}
		r.setBlock(x, y, z, growingCaveVinesBody[st])
		r.setBlock(x, y-1, z, head)
		return
	}
	if head := growingKelpNextHead[st]; head != 0 && growingKelpPlantOK {
		if y+1 >= MinY+WorldHeight || r.getBlock(x, y+1, z) != StateWater {
			return
		}
		r.setBlock(x, y, z, growingKelpPlantState)
		r.setBlock(x, y+1, z, head)
	}
}
