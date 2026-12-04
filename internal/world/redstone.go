// Core redstone signal queries, wire connectivity, dust network propagation,
// conductivity rules, block-state helpers, and per-cache cleanup hooks.

package world

import (
	"strconv"
	"strings"
	"sync"
)

// Redstone constants and tick delays.
const (
	MaxRedstonePower               = 15
	StoneButtonTickDelay           = 20  // Stone / polished blackstone button pulse duration (20 ticks)
	WoodButtonTickDelay            = 30  // Wooden / bamboo / nether button pulse duration (30 ticks)
	PressurePlateTickDelay         = 20  // Minimum pressed hold / re-check interval for pressure plates (20 ticks)
	RedstoneTorchTickDelay         = 2   // Redstone torch inversion delay (2 ticks = 1 redstone tick)
	ComparatorTickDelay            = 2   // Redstone comparator evaluation delay (2 ticks = 1 redstone tick)
	RedstoneLampTurnOffDelay       = 4   // Redstone lamp turn-off delay (4 game ticks = 2 redstone ticks)
	DispenserTickDelay             = 4   // Dispenser / dropper activation delay (4 game ticks = 2 redstone ticks)
	CrafterTickDelay               = 4   // Crafter activation delay (4 game ticks = 2 redstone ticks)
	TargetBlockArrowTickDelay      = 20  // Target block pulse duration when hit by arrow / trident (20 game ticks)
	TargetBlockProjectileTickDelay = 8   // Target block pulse duration when hit by other projectiles (8 game ticks)
	LightningRodTickDelay          = 8   // Lightning rod pulse duration when struck by lightning (8 game ticks)
	LightningRodAttractRadius      = 128 // Horizontal radius within which a lightning rod attracts lightning
	LightningRodRedirectRadius     = 128 // Radius within which a lightning rod redirects lightning
	MaxTripwireDistance            = 42  // Maximum distance between two opposing tripwire hooks
	TripwireTickDelay              = 10  // Tripwire / tripwire hook re-check and break pulse duration (10 game ticks)
	MaxPistonPushBlocks            = 12  // Maximum number of blocks a piston can push in a line
)

var (
	pressurePlateCounters     sync.Map // map[*Cache]func(x, y, z int) int
	buttonProjectileChecks    sync.Map // map[*Cache]func(x, y, z int) bool
	tripwireEntityChecks      sync.Map // map[*Cache]TripwireEntityCheckFunc
	comparatorSignalProviders sync.Map // map[*Cache]func(x, y, z int) int
	jukeboxPowerProviders     sync.Map // map[*Cache]func(x, y, z int) int
	dispenserFireListeners    sync.Map // map[*Cache]func(x, y, z int, isDropper bool)
	crafterFireListeners      sync.Map // map[*Cache]func(x, y, z int)
	railPowerChangeListeners  sync.Map // map[*Cache]func(x, y, z int, railName string, powered bool)
	daylightContextProviders  sync.Map // map[*Cache]DaylightContextProvider
)

func init() {
	registerCacheCleanup(func(c *Cache) {
		pressurePlateCounters.Delete(c)
		buttonProjectileChecks.Delete(c)
		tripwireEntityChecks.Delete(c)
		comparatorSignalProviders.Delete(c)
		jukeboxPowerProviders.Delete(c)
		dispenserFireListeners.Delete(c)
		crafterFireListeners.Delete(c)
		railPowerChangeListeners.Delete(c)
		daylightContextProviders.Delete(c)
		trappedChestOpenCounts.Range(func(k, _ any) bool {
			if key, ok := k.(trappedChestOpenKey); ok && key.c == c {
				trappedChestOpenCounts.Delete(k)
			}
			return true
		})
	})
}

// cardinalDir describes one of the four horizontal directions.
type cardinalDir struct {
	name     string
	opposite string
	dx, dz   int
}

var cardinalDirs = [4]cardinalDir{
	{name: "north", opposite: "south", dx: 0, dz: -1},
	{name: "south", opposite: "north", dx: 0, dz: 1},
	{name: "west", opposite: "east", dx: -1, dz: 0},
	{name: "east", opposite: "west", dx: 1, dz: 0},
}

func cardinalByName(name string) (cardinalDir, bool) {
	switch name {
	case "north":
		return cardinalDirs[0], true
	case "south":
		return cardinalDirs[1], true
	case "west":
		return cardinalDirs[2], true
	case "east":
		return cardinalDirs[3], true
	default:
		return cardinalDir{}, false
	}
}

func oppositeDirection(dir string) string {
	switch dir {
	case "north":
		return "south"
	case "south":
		return "north"
	case "west":
		return "east"
	case "east":
		return "west"
	case "up":
		return "down"
	case "down":
		return "up"
	default:
		return dir
	}
}

func directionOffset3D(dir string) (dx, dy, dz int, ok bool) {
	switch dir {
	case "north":
		return 0, 0, -1, true
	case "south":
		return 0, 0, 1, true
	case "west":
		return -1, 0, 0, true
	case "east":
		return 1, 0, 0, true
	case "down":
		return 0, -1, 0, true
	case "up":
		return 0, 1, 0, true
	default:
		return 0, 0, 0, false
	}
}

// IsRedstoneComponent reports whether state is a redstone wire, power source,
// diode, or redstone-controlled mechanism (door, trapdoor, piston, lamp).
func IsRedstoneComponent(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return isRedstoneComponentName(info.Name)
}

func isRedstoneComponentName(name string) bool {
	switch name {
	case "minecraft:redstone_wire", "minecraft:redstone_block",
		"minecraft:lever", "minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:repeater", "minecraft:comparator",
		"minecraft:piston", "minecraft:sticky_piston", "minecraft:piston_head",
		"minecraft:redstone_lamp", "minecraft:note_block", "minecraft:jukebox",
		"minecraft:target", "minecraft:daylight_detector", "minecraft:lightning_rod",
		"minecraft:tripwire", "minecraft:tripwire_hook",
		"minecraft:trapped_chest", "minecraft:lectern", "minecraft:observer",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:dispenser", "minecraft:dropper", "minecraft:hopper", "minecraft:crafter",
		"minecraft:command_block", "minecraft:repeating_command_block", "minecraft:chain_command_block",
		"minecraft:structure_block",
		"minecraft:detector_rail", "minecraft:powered_rail", "minecraft:activator_rail":
		return true
	}
	return strings.HasSuffix(name, "_button") ||
		strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_door") ||
		strings.HasSuffix(name, "_trapdoor") ||
		strings.HasSuffix(name, "_fence_gate") ||
		strings.HasSuffix(name, "lightning_rod")
}

// isConductiveSolidBlock reports whether state is an opaque/solid full block
// that conducts redstone power when powered by a source or wire.
func isConductiveSolidBlock(state uint16) bool {
	if isAirState(state) {
		return false
	}
	if _, _, isFluid := classifyFluidState(state); isFluid {
		return false
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	if isRedstoneComponentName(name) &&
		name != "minecraft:note_block" &&
		name != "minecraft:dispenser" &&
		name != "minecraft:dropper" &&
		name != "minecraft:crafter" &&
		name != "minecraft:redstone_lamp" &&
		name != "minecraft:target" &&
		!IsCommandBlockName(name) &&
		name != "minecraft:structure_block" {
		return false
	}
	if strings.HasSuffix(name, "_glass") || strings.HasSuffix(name, "_stained_glass") ||
		strings.HasSuffix(name, "_glass_pane") || strings.HasSuffix(name, "_leaves") ||
		strings.HasSuffix(name, "_slab") || strings.HasSuffix(name, "_stairs") ||
		strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_fence_gate") ||
		strings.HasSuffix(name, "_wall") || strings.HasSuffix(name, "_carpet") ||
		strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_bed") || strings.HasSuffix(name, "_candle") ||
		strings.HasSuffix(name, "_amethyst_bud") {
		return false
	}
	switch name {
	case "minecraft:glowstone", "minecraft:sea_lantern", "minecraft:ice",
		"minecraft:frosted_ice", "minecraft:beacon", "minecraft:conduit",
		"minecraft:TNT", "minecraft:tnt", "minecraft:Hopper", "minecraft:hopper",
		"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron",
		"minecraft:powder_snow_cauldron", "minecraft:scaffolding", "minecraft:ladder",
		"minecraft:cobweb", "minecraft:snow", "minecraft:Azalea", "minecraft:azalea",
		"minecraft:flowering_azalea", "minecraft:spawner", "minecraft:trial_spawner",
		"minecraft:vault", "minecraft:end_portal_frame", "minecraft:enchanting_table",
		"minecraft:lectern", "minecraft:composter", "minecraft:bamboo",
		"minecraft:cactus", "minecraft:sugar_cane", "minecraft:anvil",
		"minecraft:chipped_anvil", "minecraft:damaged_anvil", "minecraft:farmland",
		"minecraft:dirt_path", "minecraft:sculk_shrieker", "minecraft:decorated_pot":
		return false
	}
	return isSolidState(state)
}

// RedstonePowerAt returns the redstone signal level (0..15) at (x, y, z).
// For redstone_wire it returns the wire's power property; for power sources it
// returns their active output level; for other blocks it returns the strongest
// signal received from adjacent blocks.
func (c *Cache) RedstonePowerAt(x, y, z int) int {
	if !c.inYBounds(y) {
		return 0
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return 0
	}
	switch info.Name {
	case "minecraft:redstone_wire":
		p, _ := strconv.Atoi(info.Properties["power"])
		return clampPower(p)
	case "minecraft:redstone_block":
		return MaxRedstonePower
	case "minecraft:lever", "minecraft:detector_rail", "minecraft:observer",
		"minecraft:lightning_rod", "minecraft:tripwire_hook":
		if info.Properties["powered"] == "true" {
			return MaxRedstonePower
		}
		return 0
	case "minecraft:redstone_torch", "minecraft:redstone_wall_torch":
		if info.Properties["lit"] == "true" {
			return MaxRedstonePower
		}
		return 0
	case "minecraft:repeater", "minecraft:lectern":
		if info.Properties["powered"] == "true" {
			return MaxRedstonePower
		}
		return 0
	case "minecraft:jukebox":
		return c.jukeboxRedstoneSignalAt(x, y, z, info.Properties)
	case "minecraft:comparator":
		return c.ComparatorOutputSignalAt(x, y, z)
	case "minecraft:target":
		p, _ := strconv.Atoi(info.Properties["power"])
		p = clampPower(p)
		if nb := c.BestNeighborSignal(x, y, z); nb > p {
			return nb
		}
		return p
	case "minecraft:light_weighted_pressure_plate", "minecraft:heavy_weighted_pressure_plate",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor", "minecraft:daylight_detector":
		p, _ := strconv.Atoi(info.Properties["power"])
		return clampPower(p)
	}
	if strings.HasSuffix(info.Name, "_button") || strings.HasSuffix(info.Name, "_pressure_plate") || strings.HasSuffix(info.Name, "lightning_rod") {
		if info.Properties["powered"] == "true" {
			return MaxRedstonePower
		}
		return 0
	}
	return c.BestNeighborSignal(x, y, z)
}

// BestNeighborSignal returns the maximum redstone signal (0..15) received by
// (x, y, z) from any of its 6 neighbors (including strong power transmitted
// through adjacent conductive solid blocks).
func (c *Cache) BestNeighborSignal(x, y, z int) int {
	return c.bestNeighborSignalExcluding(x, y, z, BlockPos{}, false)
}

// IsBlockPowered reports whether (x, y, z) receives any redstone signal (> 0)
// from its neighbors.
func (c *Cache) IsBlockPowered(x, y, z int) bool {
	return c.BestNeighborSignal(x, y, z) > 0
}

// DirectSignalTo returns the strong (direct) signal (0..15) emitted by source
// block (sx, sy, sz) into adjacent target (tx, ty, tz).
func (c *Cache) DirectSignalTo(sx, sy, sz, tx, ty, tz int) int {
	return c.emittedSignalFromSource(sx, sy, sz, tx, ty, tz, true, true)
}

// WeakSignalTo returns the weak signal (0..15) emitted by source block
// (sx, sy, sz) into adjacent target (tx, ty, tz), including power conducted
// through solid blocks.
func (c *Cache) WeakSignalTo(sx, sy, sz, tx, ty, tz int) int {
	if !c.inYBounds(sy) {
		return 0
	}
	sState := c.GetBlock(sx, sy, sz)
	sig := c.emittedSignalFromSource(sx, sy, sz, tx, ty, tz, false, false)
	if isConductiveSolidBlock(sState) {
		if sp := c.strongPowerToSolidBlock(sx, sy, sz, BlockPos{X: tx, Y: ty, Z: tz}, true, false); sp > sig {
			sig = sp
		}
	}
	return sig
}

func (c *Cache) bestNeighborSignalExcluding(x, y, z int, excludePos BlockPos, hasExclude bool) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if !c.inYBounds(ny) {
			continue
		}
		if hasExclude && nx == excludePos.X && ny == excludePos.Y && nz == excludePos.Z {
			continue
		}
		sig := c.signalFromNeighborExcluding(nx, ny, nz, x, y, z, excludePos, hasExclude)
		if sig > best {
			best = sig
			if best >= MaxRedstonePower {
				return MaxRedstonePower
			}
		}
	}
	return best
}

func (c *Cache) signalFromNeighborExcluding(sx, sy, sz, tx, ty, tz int, excludePos BlockPos, hasExclude bool) int {
	sState := c.GetBlock(sx, sy, sz)
	sig := c.emittedSignalFromSource(sx, sy, sz, tx, ty, tz, false, false)
	if isConductiveSolidBlock(sState) {
		if sp := c.strongPowerToSolidBlock(sx, sy, sz, excludePos, hasExclude, false); sp > sig {
			sig = sp
		}
	}
	return sig
}

// strongPowerToSolidBlock returns the power level (0..15) injected into a
// conductive solid block at (bx, by, bz). When ignoreWire is true (used when
// computing external power for redstone_wire), only strong power sources
// (levers/buttons/plates attached to the block, lit redstone torches below the
// block, or repeaters pointing into the block) are counted so wire->block->wire
// does not self-reinforce. When ignoreWire is false (used when mechanisms,
// torches, or repeaters check if an adjacent solid block is powered), a wire
// sitting on top of or pointing into the solid block also powers it.
func (c *Cache) strongPowerToSolidBlock(bx, by, bz int, excludePos BlockPos, hasExclude, ignoreWire bool) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := bx+off[0], by+off[1], bz+off[2]
		if !c.inYBounds(ny) {
			continue
		}
		if hasExclude && nx == excludePos.X && ny == excludePos.Y && nz == excludePos.Z {
			continue
		}
		sig := c.emittedSignalFromSource(nx, ny, nz, bx, by, bz, true, ignoreWire)
		if sig > best {
			best = sig
			if best >= MaxRedstonePower {
				return MaxRedstonePower
			}
		}
	}
	return best
}

// emittedSignalFromSource returns the signal (0..15) emitted directly by the
// block at (sx, sy, sz) into adjacent cell (tx, ty, tz).
func (c *Cache) emittedSignalFromSource(sx, sy, sz, tx, ty, tz int, directOnly, ignoreWire bool) int {
	if !c.inYBounds(sy) {
		return 0
	}
	state := c.GetBlock(sx, sy, sz)
	info, ok := stateByID(state)
	if !ok {
		return 0
	}
	name := info.Name
	props := info.Properties

	switch name {
	case "minecraft:redstone_block":
		if directOnly {
			return 0
		}
		return MaxRedstonePower

	case "minecraft:jukebox":
		if directOnly {
			return 0
		}
		return c.jukeboxRedstoneSignalAt(sx, sy, sz, props)

	case "minecraft:target", "minecraft:daylight_detector":
		if directOnly {
			return 0
		}
		p, _ := strconv.Atoi(props["power"])
		return clampPower(p)

	case "minecraft:observer":
		if props["powered"] != "true" {
			return 0
		}
		bx, by, bz := ObserverOutputPos(sx, sy, sz, props["facing"])
		if tx == bx && ty == by && tz == bz {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:lightning_rod":
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly {
			return MaxRedstonePower
		}
		if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
			if tx == sx+dx && ty == sy+dy && tz == sz+dz {
				return MaxRedstonePower
			}
		}
		return 0

	case "minecraft:tripwire_hook":
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly {
			return MaxRedstonePower
		}
		if sup, ok := wallSupportPos(sx, sy, sz, name, props); ok && sup.X == tx && sup.Y == ty && sup.Z == tz {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:lectern":
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:detector_rail":
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:trapped_chest":
		sig := clampPower(c.TrappedChestOpenCountAt(sx, sy, sz))
		if sig <= 0 {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return sig
		}
		return 0

	case "minecraft:lever":
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly {
			return MaxRedstonePower
		}
		if sup, ok := attachedSupportPos(sx, sy, sz, props); ok && sup.X == tx && sup.Y == ty && sup.Z == tz {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:redstone_torch":
		if props["lit"] != "true" {
			return 0
		}
		// Standing redstone torch does not power the block below it.
		if tx == sx && ty == sy-1 && tz == sz {
			return 0
		}
		if directOnly {
			if tx == sx && ty == sy+1 && tz == sz {
				return MaxRedstonePower
			}
			return 0
		}
		return MaxRedstonePower

	case "minecraft:redstone_wall_torch":
		if props["lit"] != "true" {
			return 0
		}
		if sup, ok := wallSupportPos(sx, sy, sz, name, props); ok && sup.X == tx && sup.Y == ty && sup.Z == tz {
			return 0
		}
		if directOnly {
			if tx == sx && ty == sy+1 && tz == sz {
				return MaxRedstonePower
			}
			return 0
		}
		return MaxRedstonePower

	case "minecraft:repeater":
		if props["powered"] != "true" {
			return 0
		}
		outDX, outDZ := RepeaterOutputOffset(props["facing"])
		if tx == sx+outDX && ty == sy && tz == sz+outDZ {
			return MaxRedstonePower
		}
		return 0

	case "minecraft:comparator":
		outDX, outDZ := RepeaterOutputOffset(props["facing"])
		if tx == sx+outDX && ty == sy && tz == sz+outDZ {
			return c.ComparatorOutputSignalAt(sx, sy, sz)
		}
		return 0

	case "minecraft:light_weighted_pressure_plate", "minecraft:heavy_weighted_pressure_plate",
		"minecraft:sculk_sensor":
		p, _ := strconv.Atoi(props["power"])
		p = clampPower(p)
		if p <= 0 {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return p
		}
		return 0

	case "minecraft:calibrated_sculk_sensor":
		p, _ := strconv.Atoi(props["power"])
		p = clampPower(p)
		if p <= 0 {
			return 0
		}
		// Calibrated sculk sensor does not emit redstone power out of its amethyst calibration input side (facing.getOpposite()).
		inDX, inDZ := RepeaterOutputOffset(props["facing"])
		if tx == sx+inDX && ty == sy && tz == sz+inDZ {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return p
		}
		return 0

	case "minecraft:redstone_wire":
		if ignoreWire {
			return 0
		}
		p, _ := strconv.Atoi(props["power"])
		p = clampPower(p)
		if p <= 0 {
			return 0
		}
		// Wire powers the block directly beneath it.
		if tx == sx && ty == sy-1 && tz == sz {
			return p
		}
		// Wire never powers the block above it.
		if ty != sy {
			return 0
		}
		for _, d := range cardinalDirs {
			if tx == sx+d.dx && tz == sz+d.dz {
				if isWirePointingToward(props, d.name, d.opposite) {
					return p
				}
				return 0
			}
		}
		return 0
	}

	if strings.HasSuffix(name, "lightning_rod") {
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly {
			return MaxRedstonePower
		}
		if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
			if tx == sx+dx && ty == sy+dy && tz == sz+dz {
				return MaxRedstonePower
			}
		}
		return 0
	}

	if strings.HasSuffix(name, "_button") {
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly {
			return MaxRedstonePower
		}
		if sup, ok := attachedSupportPos(sx, sy, sz, props); ok && sup.X == tx && sup.Y == ty && sup.Z == tz {
			return MaxRedstonePower
		}
		return 0
	}

	if strings.HasSuffix(name, "_pressure_plate") {
		if props["powered"] != "true" {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return MaxRedstonePower
		}
		return 0
	}

	return 0
}

func attachedSupportPos(x, y, z int, props map[string]string) (BlockPos, bool) {
	switch props["face"] {
	case "floor":
		return BlockPos{X: x, Y: y - 1, Z: z}, true
	case "ceiling":
		return BlockPos{X: x, Y: y + 1, Z: z}, true
	default: // "wall"
		switch props["facing"] {
		case "north":
			return BlockPos{X: x, Y: y, Z: z + 1}, true
		case "south":
			return BlockPos{X: x, Y: y, Z: z - 1}, true
		case "west":
			return BlockPos{X: x + 1, Y: y, Z: z}, true
		case "east":
			return BlockPos{X: x - 1, Y: y, Z: z}, true
		default:
			return BlockPos{}, false
		}
	}
}

func isWirePointingToward(props map[string]string, dir, opposite string) bool {
	if props[dir] != "" && props[dir] != "none" {
		return true
	}
	// An isolated wire (none on all 4 sides) or a wire connected only from
	// behind (opposite side) also directs power into dir.
	for _, d := range cardinalDirs {
		if d.name == dir || d.name == opposite {
			continue
		}
		if props[d.name] != "" && props[d.name] != "none" {
			return false
		}
	}
	return true
}

func clampPower(p int) int {
	if p < 0 {
		return 0
	}
	if p > MaxRedstonePower {
		return MaxRedstonePower
	}
	return p
}

// propagateRedstoneAround recalculates redstone dust connection shapes and
// power levels (0..15 with decay), evaluates redstone torch inversions and
// comparators, schedules repeater delays, and updates doors, trapdoors, lamps,
// note blocks, dispensers, droppers, crafters, and pistons affected by a change at (x, y, z).
func (c *Cache) propagateRedstoneAround(x, y, z int, oldState, newState uint16, res *BlockUpdateResult) {
	if !c.allowChainedNeighborUpdate() {
		return
	}
	toggledTorches := make(map[BlockPos]bool)
	evaluatedComparators := make(map[BlockPos]int)
	lastComparatorOutput := make(map[BlockPos]int)
	seeds := []BlockPos{{X: x, Y: y, Z: z}}
	if sup, ok := redstoneSupportOf(x, y, z, oldState); ok {
		seeds = append(seeds, sup)
	}
	if sup, ok := redstoneSupportOf(x, y, z, newState); ok {
		seeds = append(seeds, sup)
	}
	if res != nil {
		for _, ch := range res.Changes {
			seeds = append(seeds, ch.Pos)
			if sup, ok := redstoneSupportOf(ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.OldState); ok {
				seeds = append(seeds, sup)
			}
		}
	}

	for pass := 0; pass < 8 && len(seeds) > 0; pass++ {
		wireChanged := c.recalculateWireNetworksAround(seeds, res)
		allSeeds := make([]BlockPos, 0, len(seeds)+len(wireChanged)*2)
		allSeeds = append(allSeeds, seeds...)
		minY, maxY := c.yBounds()
		for _, wp := range wireChanged {
			allSeeds = append(allSeeds, wp)
			if wp.Y > minY {
				allSeeds = append(allSeeds, BlockPos{X: wp.X, Y: wp.Y - 1, Z: wp.Z})
			}
		}

		candidates := c.collectMechanismCandidates(allSeeds)
		var nextSeeds []BlockPos

		for _, pos := range candidates {
			if pos.Y < minY || pos.Y >= maxY {
				continue
			}
			st := c.GetBlock(pos.X, pos.Y, pos.Z)
			info, ok := stateByID(st)
			if !ok {
				continue
			}
			switch {
			case info.Name == "minecraft:redstone_torch" || info.Name == "minecraft:redstone_wall_torch":
				wantLit := !c.isTorchSupportPowered(pos.X, pos.Y, pos.Z, info)
				curLit := info.Properties["lit"] == "true"
				if wantLit != curLit {
					if wantLit && c.IsRedstoneTorchBurnedOutAt(pos.X, pos.Y, pos.Z) {
						if !c.HasPendingBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone) {
							c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay)
						}
						continue
					}
					if toggledTorches[pos] {
						// Prevent infinite combinational oscillation; schedule delayed flip.
						c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchTickDelay)
						continue
					}
					toggledTorches[pos] = true
					litStr := "false"
					if wantLit {
						litStr = "true"
					}
					if nextSt, ok := withStateProperty(st, "lit", litStr); ok {
						if c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res) {
							if !wantLit {
								if _, burnedOut := c.RecordRedstoneTorchToggleAt(pos.X, pos.Y, pos.Z); burnedOut {
									c.RescheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay, TickPriorityNormal)
								}
							}
							nextSeeds = append(nextSeeds, pos)
							nextSeeds = append(nextSeeds, BlockPos{X: pos.X, Y: pos.Y + 1, Z: pos.Z})
						}
					}
				}

			case info.Name == "minecraft:repeater":
				c.evaluateRepeaterOnNeighbor(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:comparator":
				out := c.computeComparatorOutput(pos.X, pos.Y, pos.Z, info)
				wantPowered := "false"
				if out > 0 {
					wantPowered = "true"
				}
				prevOut, seenOut := lastComparatorOutput[pos]
				outputChanged := !seenOut || prevOut != out
				stateChanged := false
				if info.Properties["powered"] != wantPowered {
					if evaluatedComparators[pos] >= 2 {
						c.ScheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, ComparatorTickDelay, c.ComparatorTickPriority(pos.X, pos.Y, pos.Z, st))
						continue
					}
					if nextSt, ok := withStateProperty(st, "powered", wantPowered); ok {
						if c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res) {
							stateChanged = true
						}
					}
				} else if seenOut && prevOut != out && evaluatedComparators[pos] >= 2 {
					c.ScheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, ComparatorTickDelay, c.ComparatorTickPriority(pos.X, pos.Y, pos.Z, st))
					continue
				}
				lastComparatorOutput[pos] = out
				if stateChanged || outputChanged || evaluatedComparators[pos] == 0 {
					evaluatedComparators[pos]++
					outDX, outDZ := RepeaterOutputOffset(info.Properties["facing"])
					nextSeeds = append(nextSeeds, pos)
					nextSeeds = append(nextSeeds, BlockPos{X: pos.X + outDX, Y: pos.Y, Z: pos.Z + outDZ})
				}

			case strings.HasSuffix(info.Name, "_door") && !strings.HasSuffix(info.Name, "_trapdoor"):
				c.evaluateDoorRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case strings.HasSuffix(info.Name, "_trapdoor"):
				c.evaluateTrapdoorRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case strings.HasSuffix(info.Name, "_fence_gate"):
				c.evaluateFenceGateRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:redstone_lamp":
				if c.IsBlockPowered(pos.X, pos.Y, pos.Z) {
					if info.Properties["lit"] != "true" {
						if nextSt, ok := withStateProperty(st, "lit", "true"); ok {
							c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res)
						}
					}
				} else if info.Properties["lit"] == "true" {
					// Vanilla RedstoneLampBlock: turns ON immediately, but turns OFF after 4 game ticks (2 redstone ticks).
					c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneLampTurnOffDelay)
				}

			case info.Name == "minecraft:note_block":
				c.evaluateNoteBlockRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:dispenser" || info.Name == "minecraft:dropper":
				c.evaluateDispenserRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:crafter":
				c.evaluateCrafterRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case IsCommandBlockName(info.Name):
				c.evaluateCommandBlockRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:structure_block":
				c.evaluateStructureBlockRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:hopper":
				c.evaluateHopperRedstone(pos.X, pos.Y, pos.Z, st, info, res)

			case info.Name == "minecraft:powered_rail" || info.Name == "minecraft:activator_rail":
				if c.isRailAffectedBySeeds(pos, allSeeds) {
					c.evaluateRailRedstone(pos.X, pos.Y, pos.Z, st, info, res)
				}

			case info.Name == "minecraft:piston" || info.Name == "minecraft:sticky_piston":
				pistonChanged := c.evaluatePistonRedstone(pos.X, pos.Y, pos.Z, st, info, res)
				nextSeeds = append(nextSeeds, pistonChanged...)

			case IsSkullOrHeadBlockName(info.Name):
				wantPowered := boolToProp(c.IsBlockPowered(pos.X, pos.Y, pos.Z))
				if info.Properties["powered"] != wantPowered {
					if nextSt, ok := withStateProperty(st, "powered", wantPowered); ok {
						c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res)
					}
				}
			}
		}

		seeds = nextSeeds
	}
}

func redstoneSupportOf(x, y, z int, state uint16) (BlockPos, bool) {
	info, ok := stateByID(state)
	if !ok {
		return BlockPos{}, false
	}
	if info.Name == "minecraft:lever" || strings.HasSuffix(info.Name, "_button") {
		return attachedSupportPos(x, y, z, info.Properties)
	}
	if info.Name == "minecraft:tripwire_hook" {
		return wallSupportPos(x, y, z, info.Name, info.Properties)
	}
	if info.Name == "minecraft:observer" {
		bx, by, bz := ObserverOutputPos(x, y, z, info.Properties["facing"])
		return BlockPos{X: bx, Y: by, Z: bz}, true
	}
	if strings.HasSuffix(info.Name, "lightning_rod") {
		if dx, dy, dz, ok := directionOffset3D(oppositeDirection(info.Properties["facing"])); ok {
			return BlockPos{X: x + dx, Y: y + dy, Z: z + dz}, true
		}
	}
	if strings.HasSuffix(info.Name, "_pressure_plate") || info.Name == "minecraft:detector_rail" ||
		info.Name == "minecraft:lectern" || info.Name == "minecraft:sculk_sensor" || info.Name == "minecraft:calibrated_sculk_sensor" {
		return BlockPos{X: x, Y: y - 1, Z: z}, true
	}
	if info.Name == "minecraft:repeater" || info.Name == "minecraft:comparator" {
		dx, dz := RepeaterOutputOffset(info.Properties["facing"])
		return BlockPos{X: x + dx, Y: y, Z: z + dz}, true
	}
	if info.Name == "minecraft:redstone_torch" || info.Name == "minecraft:redstone_wall_torch" {
		return BlockPos{X: x, Y: y + 1, Z: z}, true
	}
	return BlockPos{}, false
}

// recalculateWireNetworksAround discovers all connected redstone_wire blocks
// near seeds, recomputes their connection shapes (north/south/east/west) and
// power levels (0..15 with 1-per-block decay), updates changed wires in the
// chunk cache, and returns the positions of wires whose state changed.
func (c *Cache) recalculateWireNetworksAround(seeds []BlockPos, res *BlockUpdateResult) []BlockPos {
	wireSet := make(map[BlockPos]bool)
	queue := make([]BlockPos, 0, 16)

	for _, s := range seeds {
		for dy := -1; dy <= 1; dy++ {
			ny := s.Y + dy
			if !c.inYBounds(ny) {
				continue
			}
			for dz := -1; dz <= 1; dz++ {
				for dx := -1; dx <= 1; dx++ {
					if absInt(dx)+absInt(dy)+absInt(dz) > 2 {
						continue
					}
					p := BlockPos{X: s.X + dx, Y: ny, Z: s.Z + dz}
					if !wireSet[p] && isBlockNamed(c.GetBlock(p.X, p.Y, p.Z), "minecraft:redstone_wire") {
						wireSet[p] = true
						queue = append(queue, p)
					}
				}
			}
		}
	}

	if len(queue) == 0 {
		return nil
	}

	// BFS to collect the entire connected redstone_wire component(s).
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for _, nb := range c.connectedWireNeighbors(cur.X, cur.Y, cur.Z) {
			if !wireSet[nb] {
				wireSet[nb] = true
				queue = append(queue, nb)
			}
		}
	}

	// 1. Compute external (non-wire) power for every wire in wireSet.
	power := make(map[BlockPos]int, len(wireSet))
	var buckets [MaxRedstonePower + 1][]BlockPos
	for _, wp := range queue {
		ext := c.externalPowerForWire(wp.X, wp.Y, wp.Z)
		power[wp] = ext
		if ext > 0 {
			buckets[ext] = append(buckets[ext], wp)
		}
	}

	// 2. Propagate wire-to-wire power with -1 decay per step from 15 down to 2.
	for lvl := MaxRedstonePower; lvl >= 2; lvl-- {
		for i := 0; i < len(buckets[lvl]); i++ {
			u := buckets[lvl][i]
			if power[u] != lvl {
				continue
			}
			nextLvl := lvl - 1
			for _, v := range c.connectedWireNeighbors(u.X, u.Y, u.Z) {
				if !wireSet[v] {
					continue
				}
				if nextLvl > power[v] {
					power[v] = nextLvl
					buckets[nextLvl] = append(buckets[nextLvl], v)
				}
			}
		}
	}

	// 3. Apply updated power and connection shapes (north/south/east/west) to each wire.
	var changed []BlockPos
	for _, wp := range queue {
		curState := c.GetBlock(wp.X, wp.Y, wp.Z)
		north, south, east, west := c.computeWireConnections(wp.X, wp.Y, wp.Z)
		newState, ok := nameToStateID("minecraft:redstone_wire", map[string]string{
			"north": north,
			"south": south,
			"east":  east,
			"west":  west,
			"power": strconv.Itoa(power[wp]),
		})
		if !ok {
			continue
		}
		if curState != newState {
			if c.setBlockRecorded(wp.X, wp.Y, wp.Z, newState, res) {
				changed = append(changed, wp)
			}
		}
	}
	return changed
}

// connectedWireNeighbors returns adjacent redstone_wire positions that share a
// conductive edge with the wire at (x, y, z) (same Y, Y+1 if (x,y+1,z) is not
// a solid conductive block that cuts the wire, or Y-1 if (nx,y,nz) is not a
// solid conductive block that cuts the wire).
func (c *Cache) connectedWireNeighbors(x, y, z int) []BlockPos {
	var out [8]BlockPos
	n := 0
	minY, maxY := c.yBounds()
	aboveBlocked := y+1 < maxY && isConductiveSolidBlock(c.GetBlock(x, y+1, z))

	for _, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := c.GetBlock(nx, y, nz)
		if isBlockNamed(horizState, "minecraft:redstone_wire") {
			out[n] = BlockPos{X: nx, Y: y, Z: nz}
			n++
		}
		// Step up to (nx, y+1, nz) if not blocked above (x, y, z).
		if !aboveBlocked && y+1 < maxY {
			if isBlockNamed(c.GetBlock(nx, y+1, nz), "minecraft:redstone_wire") {
				out[n] = BlockPos{X: nx, Y: y + 1, Z: nz}
				n++
			}
		}
		// Step down to (nx, y-1, nz) if (nx, y, nz) is not a solid conductive block.
		if y > minY && !isConductiveSolidBlock(horizState) {
			if isBlockNamed(c.GetBlock(nx, y-1, nz), "minecraft:redstone_wire") {
				out[n] = BlockPos{X: nx, Y: y - 1, Z: nz}
				n++
			}
		}
	}
	return out[:n]
}

// externalPowerForWire returns the strongest non-wire redstone signal (0..15)
// powering the redstone_wire at (x, y, z).
func (c *Cache) externalPowerForWire(x, y, z int) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if !c.inYBounds(ny) {
			continue
		}
		nState := c.GetBlock(nx, ny, nz)
		if isBlockNamed(nState, "minecraft:redstone_wire") {
			continue
		}
		sig := c.emittedSignalFromSource(nx, ny, nz, x, y, z, false, true)
		if isConductiveSolidBlock(nState) {
			if sp := c.strongPowerToSolidBlock(nx, ny, nz, BlockPos{X: x, Y: y, Z: z}, true, true); sp > sig {
				sig = sp
			}
		}
		if sig > best {
			best = sig
			if best >= MaxRedstonePower {
				return MaxRedstonePower
			}
		}
	}
	return best
}

// computeWireConnections computes the north, south, east, west connection
// properties ("none", "side", or "up") for a redstone_wire at (x, y, z).
func (c *Cache) computeWireConnections(x, y, z int) (north, south, east, west string) {
	minY, maxY := c.yBounds()
	aboveBlocked := y+1 < maxY && isConductiveSolidBlock(c.GetBlock(x, y+1, z))
	conns := [4]string{"none", "none", "none", "none"}

	for i, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := c.GetBlock(nx, y, nz)

		if !aboveBlocked && y+1 < maxY && isBlockNamed(c.GetBlock(nx, y+1, nz), "minecraft:redstone_wire") {
			if isSturdySupportBlock(horizState) {
				conns[i] = "up"
			} else {
				conns[i] = "side"
			}
			continue
		}
		if canWireConnectHorizontally(horizState, d.name) {
			conns[i] = "side"
			continue
		}
		if !isConductiveSolidBlock(horizState) && y > minY && isBlockNamed(c.GetBlock(nx, y-1, nz), "minecraft:redstone_wire") {
			conns[i] = "side"
		}
	}

	// Vanilla straight-line rule: if a wire connects on only 1 side, extend
	// the opposite side to "side" so it forms a line along that axis.
	north, south, west, east = conns[0], conns[1], conns[2], conns[3]
	nConnected := north != "none"
	sConnected := south != "none"
	wConnected := west != "none"
	eConnected := east != "none"

	if !wConnected && !eConnected {
		if nConnected && !sConnected {
			south = "side"
		} else if sConnected && !nConnected {
			north = "side"
		}
	}
	if !nConnected && !sConnected {
		if wConnected && !eConnected {
			east = "side"
		} else if eConnected && !wConnected {
			west = "side"
		}
	}
	return north, south, east, west
}

func canWireConnectHorizontally(neighborState uint16, dirFromWireToNeighbor string) bool {
	info, ok := stateByID(neighborState)
	if !ok {
		return false
	}
	name := info.Name
	switch name {
	case "minecraft:redstone_wire", "minecraft:redstone_block",
		"minecraft:lever", "minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:comparator", "minecraft:jukebox", "minecraft:target", "minecraft:daylight_detector",
		"minecraft:trapped_chest", "minecraft:lectern", "minecraft:tripwire_hook",
		"minecraft:lightning_rod", "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:detector_rail":
		return true
	case "minecraft:repeater":
		facing := info.Properties["facing"]
		return facing == dirFromWireToNeighbor || oppositeDirection(facing) == dirFromWireToNeighbor
	case "minecraft:observer":
		return info.Properties["facing"] == dirFromWireToNeighbor
	}
	return strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") || strings.HasSuffix(name, "lightning_rod")
}

func (c *Cache) collectMechanismCandidates(seeds []BlockPos) []BlockPos {
	seen := make(map[BlockPos]bool, len(seeds)*16)
	var out []BlockPos
	minY, maxY := c.yBounds()
	add := func(p BlockPos) {
		if p.Y < minY || p.Y >= maxY || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, s := range seeds {
		for dy := -2; dy <= 2; dy++ {
			for dz := -2; dz <= 2; dz++ {
				for dx := -2; dx <= 2; dx++ {
					if absInt(dx)+absInt(dy)+absInt(dz) <= 2 {
						add(BlockPos{X: s.X + dx, Y: s.Y + dy, Z: s.Z + dz})
					}
				}
			}
		}
	}
	return out
}

// BlockStateIDByProperties resolves a block name and property map to its
// block state ID.
func BlockStateIDByProperties(name string, props map[string]string) (uint16, bool) {
	return nameToStateID(name, props)
}

// BlockProperties returns a copy of the state property map for state (or nil if none).
func BlockProperties(state uint16) map[string]string {
	info, ok := stateByID(state)
	if !ok || len(info.Properties) == 0 {
		return nil
	}
	out := make(map[string]string, len(info.Properties))
	for k, v := range info.Properties {
		out[k] = v
	}
	return out
}

// WithBlockProperty returns the block state ID obtained by setting property
// prop=val on state, or (0, false) if invalid.
func WithBlockProperty(state uint16, prop, val string) (uint16, bool) {
	return withStateProperty(state, prop, val)
}
