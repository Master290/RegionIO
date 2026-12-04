package world

import (
	"strconv"
	"strings"
	"sync"
)

// Vanilla 26.1.2 Sculk, Vibration, Shrieker, and Catalyst constants.
const (
	// SculkSensorRadius is the listening radius (8 blocks) of a normal minecraft:sculk_sensor.
	SculkSensorRadius = 8.0
	// CalibratedSculkSensorRadius is the listening radius (16 blocks) of a minecraft:calibrated_sculk_sensor.
	CalibratedSculkSensorRadius = 16.0

	// SculkSensorActiveTicks is the active phase duration (30 ticks = 1.5s) of a normal sculk_sensor.
	SculkSensorActiveTicks = 30
	// CalibratedSculkSensorActiveTicks is the active phase duration (10 ticks = 0.5s) of a calibrated_sculk_sensor.
	CalibratedSculkSensorActiveTicks = 10
	// SculkSensorCooldownTicks is the cooldown phase duration (10 ticks = 0.5s) for both sensor types.
	SculkSensorCooldownTicks = 10

	// SculkSensorPhase values for the "sculk_sensor_phase" block state property.
	SculkSensorPhaseInactive = "inactive"
	SculkSensorPhaseActive   = "active"
	SculkSensorPhaseCooldown = "cooldown"

	// SculkShriekerRelayRadius is the maximum distance (8 blocks) at which an
	// activating sculk sensor triggers a nearby sculk_shrieker.
	SculkShriekerRelayRadius = 8.0
	// SculkShriekerDurationTicks is the duration (90 ticks = 4.5s) a sculk_shrieker stays shrieking=true.
	SculkShriekerDurationTicks = 90
	// SculkShriekerDarknessRadius is the radius (40 blocks) within which players receive Darkness.
	SculkShriekerDarknessRadius = 40.0
	// SculkShriekerDarknessDurationTicks is the duration (260 ticks = 13s) of Darkness applied by a shrieker.
	SculkShriekerDarknessDurationTicks = 260

	// WardenWarningMaxLevel is the maximum player warning level (4) before a Warden summon is attempted.
	WardenWarningMaxLevel = 4
	// WardenWarningCooldownTicks is the 200-tick (10s) cooldown between player warning level increments.
	WardenWarningCooldownTicks = 200
	// WardenWarningDecayTicks is the 12000-tick (10min) interval after which a player's warning level decays by 1.
	WardenWarningDecayTicks = 12000
	// WardenWarningCopyRadius is the 48-block radius within which nearby Wardens suppress warning escalation.
	WardenWarningCopyRadius = 48.0
	// WardenWarningNearbyPlayerRadius is the 16-block radius within which nearby players share warning levels.
	WardenWarningNearbyPlayerRadius = 16.0

	// SculkCatalystListenRadius is the radius (8 blocks) within which a sculk_catalyst absorbs mob death XP.
	SculkCatalystListenRadius = 8.0
	// SculkCatalystBloomTicks is the duration (8 ticks) a sculk_catalyst stays bloom=true after absorbing XP.
	SculkCatalystBloomTicks = 8
	// SculkActivatorChargeThreshold is the growthSpawnCost (10) of SculkSpreader.createLevelSpreader().
	SculkActivatorChargeThreshold = 10

	// SculkSpreader.createLevelSpreader() constants from 26.1.2.jar.
	SculkSpreaderMaxCharge             = 1000
	SculkSpreaderMaxCursors            = 32
	SculkSpreaderMaxCursorDistance     = 1024
	SculkSpreaderGrowthSpawnCost       = 10
	SculkSpreaderNoGrowthRadius        = 4
	SculkSpreaderChargeDecayRate       = 10
	SculkSpreaderAdditionalDecayRate   = 5
	SculkSpreaderShriekerPlacementRate = 11
	SculkSpreaderMaxGrowthRateRadius   = 24
)

// --- Sculk Block State Tables & Helpers ---

type sculkSensorMeta struct {
	calibrated  bool
	facing      string
	phase       string
	power       int
	waterlogged bool
}

type sculkShriekerMeta struct {
	canSummon   bool
	shrieking   bool
	waterlogged bool
}

var (
	worldSculkStatesOnce       sync.Once
	worldStateSculk            uint16
	worldStateAmethystBlock    uint16
	worldStateCatalyst         [2]uint16 // false, true
	worldSensorMetaByState     map[uint16]sculkSensorMeta
	worldShriekerMetaByState   map[uint16]sculkShriekerMeta
	worldWoolOrCarpetByState   map[uint16]bool
	worldWoolOnlyByState       map[uint16]bool
	worldSculkReplaceableState map[uint16]bool
)

func initWorldSculkStates() {
	worldSculkStatesOnce.Do(func() {
		worldSensorMetaByState = make(map[uint16]sculkSensorMeta, 512)
		worldShriekerMetaByState = make(map[uint16]sculkShriekerMeta, 16)
		worldWoolOrCarpetByState = make(map[uint16]bool, 64)
		worldWoolOnlyByState = make(map[uint16]bool, 32)
		worldSculkReplaceableState = make(map[uint16]bool, 128)

		if st, ok := nameToStateID("minecraft:sculk", nil); ok {
			worldStateSculk = st
		}
		if st, ok := nameToStateID("minecraft:amethyst_block", nil); ok {
			worldStateAmethystBlock = st
		}
		if st, ok := nameToStateID("minecraft:sculk_catalyst", map[string]string{"bloom": "false"}); ok {
			worldStateCatalyst[0] = st
		}
		if st, ok := nameToStateID("minecraft:sculk_catalyst", map[string]string{"bloom": "true"}); ok {
			worldStateCatalyst[1] = st
		}

		phases := []string{SculkSensorPhaseInactive, SculkSensorPhaseActive, SculkSensorPhaseCooldown}
		boolStrs := []string{"false", "true"}
		facings := []string{"north", "south", "west", "east"}

		for _, phase := range phases {
			for p := 0; p <= 15; p++ {
				pStr := strconv.Itoa(p)
				for _, wlStr := range boolStrs {
					wl := wlStr == "true"
					if st, ok := nameToStateID("minecraft:sculk_sensor", map[string]string{
						"power":              pStr,
						"sculk_sensor_phase": phase,
						"waterlogged":        wlStr,
					}); ok && st != StateAir {
						worldSensorMetaByState[st] = sculkSensorMeta{
							calibrated:  false,
							phase:       phase,
							power:       p,
							waterlogged: wl,
						}
					}
					for _, facing := range facings {
						if st, ok := nameToStateID("minecraft:calibrated_sculk_sensor", map[string]string{
							"facing":             facing,
							"power":              pStr,
							"sculk_sensor_phase": phase,
							"waterlogged":        wlStr,
						}); ok && st != StateAir {
							worldSensorMetaByState[st] = sculkSensorMeta{
								calibrated:  true,
								facing:      facing,
								phase:       phase,
								power:       p,
								waterlogged: wl,
							}
						}
					}
				}
			}
		}

		for _, csStr := range boolStrs {
			for _, shStr := range boolStrs {
				for _, wlStr := range boolStrs {
					if st, ok := nameToStateID("minecraft:sculk_shrieker", map[string]string{
						"can_summon":  csStr,
						"shrieking":   shStr,
						"waterlogged": wlStr,
					}); ok && st != StateAir {
						worldShriekerMetaByState[st] = sculkShriekerMeta{
							canSummon:   csStr == "true",
							shrieking:   shStr == "true",
							waterlogged: wlStr == "true",
						}
					}
				}
			}
		}

		colors := []string{
			"white", "orange", "magenta", "light_blue",
			"yellow", "lime", "pink", "gray",
			"light_gray", "cyan", "purple", "blue",
			"brown", "green", "red", "black",
		}
		for _, c := range colors {
			if st, ok := nameToStateID("minecraft:"+c+"_wool", nil); ok && st != StateAir {
				worldWoolOnlyByState[st] = true
				worldWoolOrCarpetByState[st] = true
			}
			if st, ok := nameToStateID("minecraft:"+c+"_carpet", nil); ok && st != StateAir {
				worldWoolOrCarpetByState[st] = true
			}
			if st, ok := nameToStateID("minecraft:"+c+"_terracotta", nil); ok && st != StateAir {
				worldSculkReplaceableState[st] = true
			}
		}

		// Exact #minecraft:sculk_replaceable blocks from data/minecraft/tags/block/sculk_replaceable.json in 26.1.2.jar:
		//   #base_stone_overworld: stone, granite, diorite, andesite, tuff, deepslate
		//   #substrate_overworld: dirt, coarse_dirt, rooted_dirt, mud, muddy_mangrove_roots, moss_block, pale_moss_block, grass_block, podzol, mycelium
		//   #terracotta: terracotta + 16 colored *_terracotta
		//   #nylium: crimson_nylium, warped_nylium
		//   #base_stone_nether: netherrack, basalt, blackstone
		//   direct: sand, red_sand, gravel, soul_sand, soul_soil, calcite, smooth_basalt, clay, dripstone_block, end_stone, red_sandstone, sandstone
		replaceableBlocks := []string{
			"minecraft:stone", "minecraft:granite", "minecraft:diorite", "minecraft:andesite",
			"minecraft:tuff", "minecraft:deepslate",
			"minecraft:dirt", "minecraft:coarse_dirt", "minecraft:rooted_dirt",
			"minecraft:mud", "minecraft:muddy_mangrove_roots",
			"minecraft:moss_block", "minecraft:pale_moss_block",
			"minecraft:grass_block", "minecraft:podzol", "minecraft:mycelium",
			"minecraft:terracotta",
			"minecraft:crimson_nylium", "minecraft:warped_nylium",
			"minecraft:netherrack", "minecraft:basalt", "minecraft:blackstone",
			"minecraft:sand", "minecraft:red_sand", "minecraft:gravel",
			"minecraft:soul_sand", "minecraft:soul_soil",
			"minecraft:calcite", "minecraft:smooth_basalt", "minecraft:clay",
			"minecraft:dripstone_block", "minecraft:end_stone",
			"minecraft:red_sandstone", "minecraft:sandstone",
		}
		for _, name := range replaceableBlocks {
			if st, ok := nameToStateID(name, nil); ok && st != StateAir {
				worldSculkReplaceableState[st] = true
			}
			if st, ok := nameToStateID(name, map[string]string{"snowy": "false"}); ok && st != StateAir {
				worldSculkReplaceableState[st] = true
			}
			if st, ok := nameToStateID(name, map[string]string{"snowy": "true"}); ok && st != StateAir {
				worldSculkReplaceableState[st] = true
			}
			for _, axis := range []string{"x", "y", "z"} {
				if st, ok := nameToStateID(name, map[string]string{"axis": axis}); ok && st != StateAir {
					worldSculkReplaceableState[st] = true
				}
			}
		}
	})
}

// SculkBlockState returns the block state ID for `minecraft:sculk`.
func SculkBlockState() uint16 {
	initWorldSculkStates()
	return worldStateSculk
}

// IsSculkBlock reports whether state is `minecraft:sculk`.
func IsSculkBlock(state uint16) bool {
	initWorldSculkStates()
	return state != StateAir && state == worldStateSculk
}

// SculkCatalystBlockState returns the block state ID for `minecraft:sculk_catalyst`
// with the given `bloom` property.
func SculkCatalystBlockState(bloom bool) uint16 {
	initWorldSculkStates()
	if bloom {
		return worldStateCatalyst[1]
	}
	return worldStateCatalyst[0]
}

// ParseSculkCatalystState reports whether state is a `minecraft:sculk_catalyst`
// and whether its `bloom` property is true.
func ParseSculkCatalystState(state uint16) (bloom, ok bool) {
	initWorldSculkStates()
	switch state {
	case worldStateCatalyst[0]:
		return false, state != StateAir
	case worldStateCatalyst[1]:
		return true, state != StateAir
	default:
		return false, false
	}
}

// IsSculkCatalystBlock reports whether state is `minecraft:sculk_catalyst`.
func IsSculkCatalystBlock(state uint16) bool {
	_, ok := ParseSculkCatalystState(state)
	return ok
}

// SculkSensorBlockState returns the block state ID for `minecraft:sculk_sensor`.
func SculkSensorBlockState(phase string, power int, waterlogged bool) uint16 {
	initWorldSculkStates()
	switch phase {
	case SculkSensorPhaseActive, SculkSensorPhaseCooldown:
	default:
		phase = SculkSensorPhaseInactive
	}
	if power < 0 {
		power = 0
	} else if power > 15 {
		power = 15
	}
	st, _ := nameToStateID("minecraft:sculk_sensor", map[string]string{
		"power":              strconv.Itoa(power),
		"sculk_sensor_phase": phase,
		"waterlogged":        boolToProp(waterlogged),
	})
	return st
}

// CalibratedSculkSensorBlockState returns the block state ID for
// `minecraft:calibrated_sculk_sensor`.
func CalibratedSculkSensorBlockState(facing, phase string, power int, waterlogged bool) uint16 {
	initWorldSculkStates()
	switch facing {
	case "north", "south", "west", "east":
	default:
		facing = "north"
	}
	switch phase {
	case SculkSensorPhaseActive, SculkSensorPhaseCooldown:
	default:
		phase = SculkSensorPhaseInactive
	}
	if power < 0 {
		power = 0
	} else if power > 15 {
		power = 15
	}
	st, _ := nameToStateID("minecraft:calibrated_sculk_sensor", map[string]string{
		"facing":             facing,
		"power":              strconv.Itoa(power),
		"sculk_sensor_phase": phase,
		"waterlogged":        boolToProp(waterlogged),
	})
	return st
}

// ParseSculkSensorState extracts the properties of a `minecraft:sculk_sensor`
// or `minecraft:calibrated_sculk_sensor` block state.
func ParseSculkSensorState(state uint16) (phase string, power int, waterlogged, calibrated bool, facing string, ok bool) {
	initWorldSculkStates()
	m, exists := worldSensorMetaByState[state]
	if !exists {
		return "", 0, false, false, "", false
	}
	return m.phase, m.power, m.waterlogged, m.calibrated, m.facing, true
}

// IsSculkSensorBlock reports whether state is `minecraft:sculk_sensor` or
// `minecraft:calibrated_sculk_sensor`.
func IsSculkSensorBlock(state uint16) bool {
	initWorldSculkStates()
	_, ok := worldSensorMetaByState[state]
	return ok
}

// IsCalibratedSculkSensorBlock reports whether state is `minecraft:calibrated_sculk_sensor`.
func IsCalibratedSculkSensorBlock(state uint16) bool {
	initWorldSculkStates()
	m, ok := worldSensorMetaByState[state]
	return ok && m.calibrated
}

// SculkShriekerBlockState returns the block state ID for `minecraft:sculk_shrieker`.
func SculkShriekerBlockState(canSummon, shrieking, waterlogged bool) uint16 {
	initWorldSculkStates()
	st, _ := nameToStateID("minecraft:sculk_shrieker", map[string]string{
		"can_summon":  boolToProp(canSummon),
		"shrieking":   boolToProp(shrieking),
		"waterlogged": boolToProp(waterlogged),
	})
	return st
}

// ParseSculkShriekerState extracts the properties of a `minecraft:sculk_shrieker` block state.
func ParseSculkShriekerState(state uint16) (canSummon, shrieking, waterlogged, ok bool) {
	initWorldSculkStates()
	m, exists := worldShriekerMetaByState[state]
	if !exists {
		return false, false, false, false
	}
	return m.canSummon, m.shrieking, m.waterlogged, true
}

// IsSculkShriekerBlock reports whether state is `minecraft:sculk_shrieker`.
func IsSculkShriekerBlock(state uint16) bool {
	initWorldSculkStates()
	_, ok := worldShriekerMetaByState[state]
	return ok
}

func normalizeHorizontalDir(dir string) string {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "north", "south", "west", "east":
		return strings.ToLower(strings.TrimSpace(dir))
	default:
		return "north"
	}
}

// ResolveSculkPlacementState resolves the initial block state for a player-placed
// sculk block (`sculk`, `sculk_catalyst`, `sculk_sensor`, `calibrated_sculk_sensor`,
// or `sculk_shrieker`):
//   - `sculk_sensor`, `calibrated_sculk_sensor`, and `sculk_shrieker` are
//     waterlogged when `inWaterSource` is true.
//   - `calibrated_sculk_sensor` sets `facing = playerHorizontalFacing`
//     (`CalibratedSculkSensorBlock.getStateForPlacement` -> `ctx.getHorizontalDirection()`),
//     so its amethyst calibration input (`facing.getOpposite()`) faces the player.
//   - `sculk_shrieker` placed by a player always has `can_summon=false, shrieking=false`.
func ResolveSculkPlacementState(blockName, playerHorizontalFacing string, inWaterSource bool) (uint16, bool) {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(blockName)), "minecraft:")
	switch short {
	case "sculk":
		st := SculkBlockState()
		return st, st != StateAir
	case "sculk_catalyst":
		st := SculkCatalystBlockState(false)
		return st, st != StateAir
	case "sculk_sensor":
		st := SculkSensorBlockState(SculkSensorPhaseInactive, 0, inWaterSource)
		return st, st != StateAir
	case "calibrated_sculk_sensor":
		st := CalibratedSculkSensorBlockState(normalizeHorizontalDir(playerHorizontalFacing), SculkSensorPhaseInactive, 0, inWaterSource)
		return st, st != StateAir
	case "sculk_shrieker":
		st := SculkShriekerBlockState(false, false, inWaterSource)
		return st, st != StateAir
	default:
		return StateAir, false
	}
}

func oppositeHorizontalDir(dir string) string {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "north":
		return "south"
	case "south":
		return "north"
	case "west":
		return "east"
	case "east":
		return "west"
	default:
		return "north"
	}
}

// ResolveSculkPlacementStateAt resolves the initial block state for a player-placed
// sculk block at (x, y, z) on c, automatically checking whether the target cell
// contains water (`Fluids.WATER`).
func (c *Cache) ResolveSculkPlacementStateAt(x, y, z int, blockName, playerHorizontalFacing string) (uint16, bool) {
	inWater := false
	if c != nil && y >= c.minY() && y < c.maxY() {
		inWater = isStandaloneWaterSourceOrBubble(c.GetBlock(x, y, z))
	}
	return ResolveSculkPlacementState(blockName, playerHorizontalFacing, inWater)
}

// IsSculkReplaceableBlock reports whether state is in vanilla `#minecraft:sculk_replaceable`
// and can be converted into `minecraft:sculk` by a `sculk_catalyst`.
func IsSculkReplaceableBlock(state uint16) bool {
	initWorldSculkStates()
	return worldSculkReplaceableState[state]
}

// IsWoolBlock reports whether state is one of the 16 wool blocks (`*_wool`)
// in vanilla `#minecraft:occludes_vibration_signals`.
func IsWoolBlock(state uint16) bool {
	initWorldSculkStates()
	return worldWoolOnlyByState[state]
}

// IsWoolOrCarpetBlock reports whether state is a wool block (`*_wool`) or wool
// carpet (`*_carpet`) in vanilla `#minecraft:dampens_vibrations`.
func IsWoolOrCarpetBlock(state uint16) bool {
	initWorldSculkStates()
	return worldWoolOrCarpetByState[state]
}

// IsWoolOrCarpetName reports whether blockOrItemName is a wool block or wool carpet
// in vanilla `#minecraft:dampens_vibrations`.
func IsWoolOrCarpetName(blockOrItemName string) bool {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(blockOrItemName)), "minecraft:")
	if short == "moss_carpet" || short == "pale_moss_carpet" {
		return false
	}
	return strings.HasSuffix(short, "_wool") || strings.HasSuffix(short, "_carpet")
}

// --- World-Side Sculk Sensor, Shrieker & Catalyst State Transitions ---

// ActivateSculkSensorAt transitions an inactive `sculk_sensor` or
// `calibrated_sculk_sensor` at (x, y, z) on c into `sculk_sensor_phase="active"`
// with the given redstone `power` (clamped to 1..15), preserving `waterlogged`
// and `facing`, and propagates redstone and comparator updates.
// Returns the active phase duration (`30` for normal, `10` for calibrated).
func (c *Cache) ActivateSculkSensorAt(x, y, z, power int) (activeTicks int, waterlogged, calibrated bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return 0, false, false, res
	}
	phase, _, wl, cal, facing, ok := ParseSculkSensorState(c.GetBlock(x, y, z))
	if !ok || phase != SculkSensorPhaseInactive {
		return 0, wl, cal, res
	}
	if power < 1 {
		power = 1
	} else if power > MaxRedstonePower {
		power = MaxRedstonePower
	}
	var targetState uint16
	if cal {
		activeTicks = CalibratedSculkSensorActiveTicks
		targetState = CalibratedSculkSensorBlockState(facing, SculkSensorPhaseActive, power, wl)
	} else {
		activeTicks = SculkSensorActiveTicks
		targetState = SculkSensorBlockState(SculkSensorPhaseActive, power, wl)
	}
	_, res = c.ApplySculkSensorRedstoneState(x, y, z, targetState)
	compRes := c.UpdateComparatorsAround(x, y, z)
	res.merge(compRes)
	return activeTicks, wl, cal, res
}

// CooldownSculkSensorAt transitions an active `sculk_sensor` or
// `calibrated_sculk_sensor` at (x, y, z) on c into `sculk_sensor_phase="cooldown"`
// with `power=0`, preserving `waterlogged` and `facing`, and propagates redstone updates.
func (c *Cache) CooldownSculkSensorAt(x, y, z int) (waterlogged bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	_, _, wl, cal, facing, ok := ParseSculkSensorState(c.GetBlock(x, y, z))
	if !ok {
		return false, res
	}
	var targetState uint16
	if cal {
		targetState = CalibratedSculkSensorBlockState(facing, SculkSensorPhaseCooldown, 0, wl)
	} else {
		targetState = SculkSensorBlockState(SculkSensorPhaseCooldown, 0, wl)
	}
	_, res = c.ApplySculkSensorRedstoneState(x, y, z, targetState)
	compRes := c.UpdateComparatorsAround(x, y, z)
	res.merge(compRes)
	return wl, res
}

// DeactivateSculkSensorAt transitions a `sculk_sensor` or `calibrated_sculk_sensor`
// at (x, y, z) on c into `sculk_sensor_phase="inactive"` with `power=0`,
// preserving `waterlogged` and `facing`.
func (c *Cache) DeactivateSculkSensorAt(x, y, z int) (res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return res
	}
	_, _, wl, cal, facing, ok := ParseSculkSensorState(c.GetBlock(x, y, z))
	if !ok {
		return res
	}
	var targetState uint16
	if cal {
		targetState = CalibratedSculkSensorBlockState(facing, SculkSensorPhaseInactive, 0, wl)
	} else {
		targetState = SculkSensorBlockState(SculkSensorPhaseInactive, 0, wl)
	}
	_, res = c.ApplySculkSensorRedstoneState(x, y, z, targetState)
	compRes := c.UpdateComparatorsAround(x, y, z)
	res.merge(compRes)
	return res
}

// FindAdjacentAmethystBlocks returns the coordinates of all `minecraft:amethyst_block`
// blocks directly adjacent (6 faces, in vanilla `Direction.values()` order) to (x, y, z) on c.
func (c *Cache) FindAdjacentAmethystBlocks(x, y, z int) [][3]int {
	if c == nil {
		return nil
	}
	initWorldSculkStates()
	if worldStateAmethystBlock == StateAir {
		return nil
	}
	var out [][3]int
	for _, d := range allMultifaceDirs {
		ax, ay, az := x+d.dx, y+d.dy, z+d.dz
		if ay < c.minY() || ay >= c.maxY() {
			continue
		}
		if c.GetBlock(ax, ay, az) == worldStateAmethystBlock {
			out = append(out, [3]int{ax, ay, az})
		}
	}
	return out
}

// SetSculkShriekerShriekingAt updates the `shrieking` property of a
// `minecraft:sculk_shrieker` at (x, y, z) on c while preserving `can_summon`
// and `waterlogged`.
func (c *Cache) SetSculkShriekerShriekingAt(x, y, z int, shrieking bool) (canSummon, waterlogged, changed bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, false, false, res
	}
	cs, curShrieking, wl, ok := ParseSculkShriekerState(c.GetBlock(x, y, z))
	if !ok {
		return false, false, false, res
	}
	if curShrieking == shrieking {
		return cs, wl, false, res
	}
	nextState := SculkShriekerBlockState(cs, shrieking, wl)
	changed = c.setBlockRecorded(x, y, z, nextState, &res)
	return cs, wl, changed, res
}

// TriggerSculkCatalystBloomAt sets `bloom="true"` on a `minecraft:sculk_catalyst`
// at (x, y, z) on c.
func (c *Cache) TriggerSculkCatalystBloomAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	bloom, ok := ParseSculkCatalystState(c.GetBlock(x, y, z))
	if !ok {
		return false, res
	}
	if bloom {
		return true, res
	}
	nextState := SculkCatalystBlockState(true)
	changed := c.setBlockRecorded(x, y, z, nextState, &res)
	return changed, res
}

// FinishSculkCatalystBloomAt resets `bloom="false"` on a `minecraft:sculk_catalyst`
// at (x, y, z) on c.
func (c *Cache) FinishSculkCatalystBloomAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	bloom, ok := ParseSculkCatalystState(c.GetBlock(x, y, z))
	if !ok || !bloom {
		return false, res
	}
	nextState := SculkCatalystBlockState(false)
	changed := c.setBlockRecorded(x, y, z, nextState, &res)
	return changed, res
}
