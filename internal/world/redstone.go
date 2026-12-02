package world

import (
	"math"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/nbt"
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

// SetCrafterFireListener registers an optional callback invoked when a
// scheduled 4-tick redstone update fires on a triggered crafter at (x, y, z).
func (c *Cache) SetCrafterFireListener(fn func(x, y, z int)) {
	if fn == nil {
		crafterFireListeners.Delete(c)
		return
	}
	crafterFireListeners.Store(c, fn)
}

func (c *Cache) fireCrafterAt(x, y, z int) {
	if v, ok := crafterFireListeners.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int)); ok && fn != nil {
			fn(x, y, z)
		}
	}
}

// SetRailPowerChangeListener registers an optional callback invoked whenever a
// `minecraft:powered_rail` or `minecraft:activator_rail` at (x, y, z) changes
// its redstone `powered` property.
func (c *Cache) SetRailPowerChangeListener(fn func(x, y, z int, railName string, powered bool)) {
	if fn == nil {
		railPowerChangeListeners.Delete(c)
		return
	}
	railPowerChangeListeners.Store(c, fn)
}

func (c *Cache) notifyRailPowerChanged(x, y, z int, railName string, powered bool) {
	if v, ok := railPowerChangeListeners.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int, string, bool)); ok && fn != nil {
			fn(x, y, z, railName, powered)
		}
	}
}

// SetDispenserFireListener registers an optional callback invoked when a
// scheduled 4-tick redstone update fires on a triggered dispenser or dropper at
// (x, y, z).
func (c *Cache) SetDispenserFireListener(fn func(x, y, z int, isDropper bool)) {
	if fn == nil {
		dispenserFireListeners.Delete(c)
		return
	}
	dispenserFireListeners.Store(c, fn)
}

func (c *Cache) fireDispenserAt(x, y, z int, isDropper bool) {
	if v, ok := dispenserFireListeners.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int, bool)); ok && fn != nil {
			fn(x, y, z, isDropper)
		}
	}
}

// SetPressurePlateEntityCounter registers an optional callback used when a
// pressure plate's scheduled release tick fires to check how many entities still
// occupy (x, y, z). When unset (or when the callback returns 0), the pressure
// plate releases to its unpowered state once its timer expires.
func (c *Cache) SetPressurePlateEntityCounter(fn func(x, y, z int) int) {
	if fn == nil {
		pressurePlateCounters.Delete(c)
		return
	}
	pressurePlateCounters.Store(c, fn)
}

func (c *Cache) countEntitiesOnPlate(x, y, z int) int {
	if v, ok := pressurePlateCounters.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) int); ok && fn != nil {
			return fn(x, y, z)
		}
	}
	return 0
}

// SetButtonProjectileCheck registers an optional callback used when a wooden /
// projectile-sensitive button's scheduled release tick fires to check whether an
// arrow or trident still intersects the button at (x, y, z). While true, the
// button stays powered and re-schedules its release check.
func (c *Cache) SetButtonProjectileCheck(fn func(x, y, z int) bool) {
	if fn == nil {
		buttonProjectileChecks.Delete(c)
		return
	}
	buttonProjectileChecks.Store(c, fn)
}

func (c *Cache) hasProjectileInButton(x, y, z int) bool {
	if v, ok := buttonProjectileChecks.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) bool); ok && fn != nil {
			return fn(x, y, z)
		}
	}
	return false
}

// SetComparatorSignalProvider registers an optional callback that returns the
// analog comparator signal (0..15) for a block or attached entity (such as an
// item frame returning 0..8 via ItemFrameComparatorSignalAt, a lectern, or a
// container) at (x, y, z).
func (c *Cache) SetComparatorSignalProvider(fn func(x, y, z int) int) {
	if fn == nil {
		comparatorSignalProviders.Delete(c)
		return
	}
	comparatorSignalProviders.Store(c, fn)
}

func (c *Cache) customComparatorSignalAt(x, y, z int) int {
	if v, ok := comparatorSignalProviders.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) int); ok && fn != nil {
			return clampPower(fn(x, y, z))
		}
	}
	return 0
}

// SetJukeboxPowerProvider registers an optional callback that returns the
// active redstone power (15 while a song is playing, 0 when finished or empty)
// emitted by a minecraft:jukebox at (x, y, z).
func (c *Cache) SetJukeboxPowerProvider(fn func(x, y, z int) int) {
	if fn == nil {
		jukeboxPowerProviders.Delete(c)
		return
	}
	jukeboxPowerProviders.Store(c, fn)
}

func (c *Cache) jukeboxRedstoneSignalAt(x, y, z int, props map[string]string) int {
	if v, ok := jukeboxPowerProviders.Load(c); ok && v != nil {
		if fn, ok := v.(func(int, int, int) int); ok && fn != nil {
			return clampPower(fn(x, y, z))
		}
	}
	if props["has_record"] == "true" {
		return MaxRedstonePower
	}
	return 0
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

// RepeaterInputOffset returns the (dx, dz) offset of the input block relative
// to a repeater with the given "facing" property (matching vanilla DiodeBlock,
// where FACING points toward the input side).
func RepeaterInputOffset(facing string) (dx, dz int) {
	if d, ok := cardinalByName(facing); ok {
		return d.dx, d.dz
	}
	return 0, -1
}

// RepeaterOutputOffset returns the (dx, dz) offset of the output front block
// relative to a repeater with the given "facing" property (matching vanilla
// DiodeBlock, where output is emitted toward FACING.getOpposite()).
func RepeaterOutputOffset(facing string) (dx, dz int) {
	if d, ok := cardinalByName(facing); ok {
		if opp, ok := cardinalByName(d.opposite); ok {
			return opp.dx, opp.dz
		}
	}
	return 0, 1
}

// RepeaterDelayTicks returns the tick delay (1..4) for a repeater state.
func RepeaterDelayTicks(state uint16) int {
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:repeater" {
		return 1
	}
	d, err := strconv.Atoi(info.Properties["delay"])
	if err != nil || d < 1 {
		return 1
	}
	if d > 4 {
		return 4
	}
	return d
}

// ButtonTickDelay returns the pulse duration in game ticks for a button state
// (20 ticks for stone/polished_blackstone buttons, 30 ticks for wooden/nether/bamboo buttons).
func ButtonTickDelay(state uint16) int {
	info, ok := stateByID(state)
	if !ok {
		return StoneButtonTickDelay
	}
	switch info.Name {
	case "minecraft:stone_button", "minecraft:polished_blackstone_button":
		return StoneButtonTickDelay
	default:
		return WoodButtonTickDelay
	}
}

// IsProjectileSensitiveButton reports whether state is a wooden, bamboo, or
// nether button that can be activated and held down by arrows / tridents
// (stone and polished_blackstone buttons ignore projectiles).
func IsProjectileSensitiveButton(state uint16) bool {
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_button") {
		return false
	}
	switch info.Name {
	case "minecraft:stone_button", "minecraft:polished_blackstone_button":
		return false
	default:
		return true
	}
}

// IsMobOnlyPressurePlate reports whether state is a stone or polished_blackstone
// pressure plate, which in vanilla only activates for living entities / players /
// armor stands (ignoring dropped items and arrows), whereas wooden and weighted
// pressure plates count all entities including dropped items.
func IsMobOnlyPressurePlate(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:stone_pressure_plate", "minecraft:polished_blackstone_pressure_plate":
		return true
	default:
		return false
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
	if y < MinY || y >= MinY+WorldHeight {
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
	if sy < MinY || sy >= MinY+WorldHeight {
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
		if ny < MinY || ny >= MinY+WorldHeight {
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
		if ny < MinY || ny >= MinY+WorldHeight {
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
	if sy < MinY || sy >= MinY+WorldHeight {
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

// ToggleLever flips the "powered" state of a minecraft:lever at (x, y, z) and
// propagates redstone power to connected dust and mechanisms.
func (c *Cache) ToggleLever(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:lever" {
		return false, res
	}
	nextPowered := "true"
	if info.Properties["powered"] == "true" {
		nextPowered = "false"
	}
	nextState, ok := withStateProperty(state, "powered", nextPowered)
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
		return true, res
	}
	return false, res
}

// PressButton activates a stone or wooden button at (x, y, z), setting
// powered="true", propagating redstone power, and scheduling an automatic
// release after 20 ticks (stone/blackstone) or 30 ticks (wooden/bamboo/nether).
func (c *Cache) PressButton(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_button") {
		return false, res
	}
	delay := ButtonTickDelay(state)
	if info.Properties["powered"] == "true" {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, delay)
		return true, res
	}
	nextState, ok := withStateProperty(state, "powered", "true")
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, delay)
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
		return true, res
	}
	return false, res
}

// HitButtonWithProjectile activates a projectile-sensitive (wooden/bamboo/nether)
// button at (x, y, z) when struck by an arrow or trident. Stone and polished
// blackstone buttons ignore projectiles and return (false, empty).
func (c *Cache) HitButtonWithProjectile(x, y, z int) (bool, BlockUpdateResult) {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false, BlockUpdateResult{}
	}
	state := c.GetBlock(x, y, z)
	if !IsProjectileSensitiveButton(state) {
		return false, BlockUpdateResult{}
	}
	return c.PressButton(x, y, z)
}

// UpdatePressurePlateEntities updates the pressure plate at (x, y, z) for the
// given number of entities standing on it:
//   - stone and wooden pressure plates set powered="true" when entityCount > 0
//     and powered="false" when entityCount <= 0.
//   - light_weighted_pressure_plate sets power = min(15, entityCount).
//   - heavy_weighted_pressure_plate sets power = min(15, ceil(entityCount / 10)).
//
// When activated, a 20-tick release check is scheduled automatically.
func (c *Cache) UpdatePressurePlateEntities(x, y, z, entityCount int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_pressure_plate") {
		return false, res
	}
	if entityCount < 0 {
		entityCount = 0
	}

	var nextState uint16
	switch info.Name {
	case "minecraft:light_weighted_pressure_plate":
		p := clampPower(entityCount)
		nextState, ok = withStateProperty(state, "power", strconv.Itoa(p))
	case "minecraft:heavy_weighted_pressure_plate":
		p := 0
		if entityCount > 0 {
			p = clampPower((entityCount + 9) / 10)
		}
		nextState, ok = withStateProperty(state, "power", strconv.Itoa(p))
	default:
		want := "false"
		if entityCount > 0 {
			want = "true"
		}
		nextState, ok = withStateProperty(state, "powered", want)
	}
	if !ok {
		return false, res
	}
	if entityCount > 0 {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, PressurePlateTickDelay)
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
	}
	return true, res
}

// StepOnPressurePlate is a convenience wrapper around UpdatePressurePlateEntities.
func (c *Cache) StepOnPressurePlate(x, y, z, entityCount int) (bool, BlockUpdateResult) {
	return c.UpdatePressurePlateEntities(x, y, z, entityCount)
}

// CycleRepeaterDelay cycles the delay property of a minecraft:repeater at
// (x, y, z) from 1 -> 2 -> 3 -> 4 -> 1.
func (c *Cache) CycleRepeaterDelay(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:repeater" {
		return false, res
	}
	curDelay, _ := strconv.Atoi(info.Properties["delay"])
	nextDelay := (curDelay % 4) + 1
	if nextDelay < 1 || nextDelay > 4 {
		nextDelay = 1
	}
	nextState, ok := withStateProperty(state, "delay", strconv.Itoa(nextDelay))
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		return true, res
	}
	return false, res
}

// ToggleComparatorMode switches a minecraft:comparator at (x, y, z) between
// "compare" and "subtract" mode and re-evaluates its output signal.
func (c *Cache) ToggleComparatorMode(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:comparator" {
		return false, res
	}
	nextMode := "subtract"
	if info.Properties["mode"] == "subtract" {
		nextMode = "compare"
	}
	nextState, ok := withStateProperty(state, "mode", nextMode)
	if !ok {
		return false, res
	}
	if !c.setBlockRecorded(x, y, z, nextState, &res) {
		return false, res
	}
	c.propagateRedstoneAround(x, y, z, state, nextState, &res)
	return true, res
}

// UpdateComparatorAt re-evaluates the minecraft:comparator at (x, y, z) and
// propagates its analog output signal (0..15) to connected redstone dust and
// mechanisms.
func (c *Cache) UpdateComparatorAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:comparator" {
		return false, res
	}
	out := c.computeComparatorOutput(x, y, z, info)
	wantPowered := "false"
	if out > 0 {
		wantPowered = "true"
	}
	curState := state
	if info.Properties["powered"] != wantPowered {
		if nextState, ok := withStateProperty(state, "powered", wantPowered); ok {
			if c.setBlockRecorded(x, y, z, nextState, &res) {
				curState = nextState
			}
		}
	}
	c.propagateRedstoneAround(x, y, z, state, curState, &res)
	return len(res.Changes) > 0, res
}

// UpdateComparatorsAround re-evaluates any minecraft:comparator within 2 blocks
// horizontally of (x, y, z) (matching both direct rear adjacency and reading
// through a solid conductive block) and propagates any changed output signals.
func (c *Cache) UpdateComparatorsAround(x, y, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return res
	}
	st := c.GetBlock(x, y, z)
	c.propagateRedstoneAround(x, y, z, st, st, &res)
	return res
}

// ComparatorOutputSignalAt returns the active analog redstone signal (0..15)
// emitted by a minecraft:comparator at (x, y, z).
func (c *Cache) ComparatorOutputSignalAt(x, y, z int) int {
	if y < MinY || y >= MinY+WorldHeight {
		return 0
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:comparator" {
		return 0
	}
	out := c.computeComparatorOutput(x, y, z, info)
	if out > 0 {
		return out
	}
	return 0
}

func (c *Cache) computeComparatorOutput(x, y, z int, info stateName) int {
	facing := info.Properties["facing"]
	rear := c.comparatorRearSignal(x, y, z, facing)
	if rear <= 0 {
		return 0
	}
	side := c.comparatorSideSignal(x, y, z, facing)
	if info.Properties["mode"] == "subtract" {
		return clampPower(rear - side)
	}
	if rear >= side {
		return clampPower(rear)
	}
	return 0
}

func hasAnalogOutputSignal(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:jukebox", "minecraft:lectern", "minecraft:composter",
		"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron",
		"minecraft:cake", "minecraft:end_portal_frame", "minecraft:respawn_anchor",
		"minecraft:beehive", "minecraft:bee_nest", "minecraft:brewing_stand",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:dispenser", "minecraft:dropper", "minecraft:hopper",
		"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:chiseled_bookshelf", "minecraft:decorated_pot", "minecraft:crafter",
		"minecraft:command_block", "minecraft:repeating_command_block", "minecraft:chain_command_block",
		"minecraft:detector_rail":
		return true
	}
	if IsCandleCakeBlockName(info.Name) || IsCopperBulbBlock(state) || IsCopperGolemStatueBlock(state) || IsCopperChestBlock(state) {
		return true
	}
	return strings.HasSuffix(info.Name, "shulker_box")
}

func (c *Cache) comparatorRearSignal(x, y, z int, facing string) int {
	inDX, inDZ := RepeaterInputOffset(facing)
	ix, iy, iz := x+inDX, y, z+inDZ
	if iy < MinY || iy >= MinY+WorldHeight {
		return 0
	}
	inState := c.GetBlock(ix, iy, iz)
	if hasAnalogOutputSignal(inState) {
		return clampPower(c.analogSignalAt(ix, iy, iz))
	}
	sig := c.repeaterInputSignal(x, y, z, facing)
	if analog := c.analogSignalAt(ix, iy, iz); analog > sig {
		sig = analog
	}
	if sig < MaxRedstonePower && isConductiveSolidBlock(inState) {
		ix2, iz2 := x+2*inDX, z+2*inDZ
		farState := c.GetBlock(ix2, iy, iz2)
		if hasAnalogOutputSignal(farState) {
			// In vanilla ComparatorBlock.getInputSignal, when the rear solid
			// block's signal is < 15 and the block behind it has an analog output
			// (e.g. a container), the container's analog signal overrides the
			// solid block's < 15 signal (even when the container is empty -> 0).
			sig = c.analogSignalAt(ix2, iy, iz2)
		} else if analogFar := c.analogSignalAt(ix2, iy, iz2); analogFar > sig {
			sig = analogFar
		}
	}
	return clampPower(sig)
}

func (c *Cache) comparatorSideSignal(x, y, z int, facing string) int {
	best := 0
	for _, d := range cardinalDirs {
		// Check only the two sides perpendicular to the comparator's facing axis.
		if d.name == facing || d.opposite == facing {
			continue
		}
		sx, sz := x+d.dx, z+d.dz
		sState := c.GetBlock(sx, y, sz)
		sInfo, ok := stateByID(sState)
		if !ok {
			continue
		}
		var sig int
		switch sInfo.Name {
		case "minecraft:redstone_wire":
			p, _ := strconv.Atoi(sInfo.Properties["power"])
			sig = clampPower(p)
		case "minecraft:redstone_block":
			sig = MaxRedstonePower
		case "minecraft:repeater":
			if sInfo.Properties["powered"] == "true" {
				outDX, outDZ := RepeaterOutputOffset(sInfo.Properties["facing"])
				if sx+outDX == x && sz+outDZ == z {
					sig = MaxRedstonePower
				}
			}
		case "minecraft:comparator":
			outDX, outDZ := RepeaterOutputOffset(sInfo.Properties["facing"])
			if sx+outDX == x && sz+outDZ == z {
				sig = c.ComparatorOutputSignalAt(sx, y, sz)
			}
		}
		if sig > best {
			best = sig
		}
	}
	return best
}

func (c *Cache) analogSignalAt(x, y, z int) int {
	if y < MinY || y >= MinY+WorldHeight {
		return 0
	}
	sig := c.customComparatorSignalAt(x, y, z)
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return sig
	}
	var blockSig int
	switch info.Name {
	case "minecraft:composter":
		lvl, _ := strconv.Atoi(info.Properties["level"])
		blockSig = clampPower(lvl)
	case "minecraft:beehive", "minecraft:bee_nest":
		lvl, _ := strconv.Atoi(info.Properties["honey_level"])
		blockSig = clampPower(lvl)
	case "minecraft:water_cauldron", "minecraft:powder_snow_cauldron":
		lvl, _ := strconv.Atoi(info.Properties["level"])
		blockSig = clampPower(lvl)
	case "minecraft:lava_cauldron":
		blockSig = 3
	case "minecraft:brewing_stand":
		if sig == 0 {
			bottles := 0
			if info.Properties["has_bottle_0"] == "true" {
				bottles++
			}
			if info.Properties["has_bottle_1"] == "true" {
				bottles++
			}
			if info.Properties["has_bottle_2"] == "true" {
				bottles++
			}
			if bottles > 0 {
				blockSig = (bottles*14)/5 + 1
			}
		}
	case "minecraft:cake":
		bites, _ := strconv.Atoi(info.Properties["bites"])
		if bites >= 0 && bites < 7 {
			blockSig = (7 - bites) * 2
		}
	case "minecraft:end_portal_frame":
		if info.Properties["eye"] == "true" {
			blockSig = MaxRedstonePower
		}
	case "minecraft:respawn_anchor":
		charges, _ := strconv.Atoi(info.Properties["charges"])
		switch charges {
		case 1:
			blockSig = 3
		case 2:
			blockSig = 7
		case 3:
			blockSig = 11
		case 4:
			blockSig = MaxRedstonePower
		}
	case "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor":
		blockSig = c.SculkSensorComparatorSignalAt(x, y, z)
	default:
		if IsCommandBlockName(info.Name) {
			blockSig = c.CommandBlockComparatorSignalAt(x, y, z)
		} else if IsCandleCakeBlockName(info.Name) {
			blockSig = FullCakeComparatorSignal
		} else if IsCopperBulbBlock(state) || IsCopperGolemStatueBlock(state) || IsCopperChestBlock(state) {
			blockSig = c.CopperBlockComparatorSignalAt(x, y, z)
		}
	}
	if blockSig > sig {
		sig = blockSig
	}
	return clampPower(sig)
}

// ToggleDoor toggles the open state of a non-iron door at (x, y, z) (updating
// both upper and lower halves).
func (c *Cache) ToggleDoor(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_door") || strings.HasSuffix(info.Name, "_trapdoor") {
		return false, res
	}
	if info.Name == "minecraft:iron_door" {
		return false, res
	}
	nextOpen := "true"
	if info.Properties["open"] == "true" {
		nextOpen = "false"
	}
	c.setDoorOpenAndPowered(x, y, z, info, nextOpen, info.Properties["powered"], &res)
	return len(res.Changes) > 0, res
}

// ToggleTrapdoor toggles the open state of a non-iron trapdoor at (x, y, z).
func (c *Cache) ToggleTrapdoor(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_trapdoor") || info.Name == "minecraft:iron_trapdoor" {
		return false, res
	}
	nextOpen := "true"
	if info.Properties["open"] == "true" {
		nextOpen = "false"
	}
	nextState, ok := withStateProperty(state, "open", nextOpen)
	if !ok {
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		return true, res
	}
	return false, res
}

// InteractRedstoneBlock handles a player right-click on a lever, button,
// repeater, comparator, daylight detector, note block, non-iron door, or
// non-iron trapdoor at (x, y, z).
func (c *Cache) InteractRedstoneBlock(x, y, z int) (bool, BlockUpdateResult) {
	if y < MinY || y >= MinY+WorldHeight {
		return false, BlockUpdateResult{}
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return false, BlockUpdateResult{}
	}
	switch {
	case info.Name == "minecraft:lever":
		return c.ToggleLever(x, y, z)
	case strings.HasSuffix(info.Name, "_button"):
		return c.PressButton(x, y, z)
	case info.Name == "minecraft:repeater":
		return c.CycleRepeaterDelay(x, y, z)
	case info.Name == "minecraft:comparator":
		return c.ToggleComparatorMode(x, y, z)
	case info.Name == "minecraft:daylight_detector":
		return c.ToggleDaylightDetector(x, y, z)
	case info.Name == "minecraft:note_block":
		_, _, _, res := c.TuneNoteBlock(x, y, z)
		return true, res
	case strings.HasSuffix(info.Name, "_trapdoor"):
		return c.ToggleTrapdoor(x, y, z)
	case strings.HasSuffix(info.Name, "_door"):
		return c.ToggleDoor(x, y, z)
	case strings.HasSuffix(info.Name, "_fence_gate"):
		return c.ToggleFenceGate(x, y, z, "")
	case info.Name == "minecraft:moving_piston":
		return c.InteractMovingPistonBlockAt(x, y, z)
	default:
		return false, BlockUpdateResult{}
	}
}

// stepRedstoneUpdate executes a scheduled UpdateRedstone tick at (x, y, z) for
// buttons (timed release), pressure plates (entity re-check / release),
// repeaters (delayed turn-on / turn-off), comparators, redstone torches,
// redstone lamps, observers, target blocks, lightning rods, tripwires, pistons,
// dispensers, droppers, and crafters.
func (c *Cache) stepRedstoneUpdate(x, y, z int, res *BlockUpdateResult) {
	if y < MinY || y >= MinY+WorldHeight {
		return
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return
	}
	name := info.Name
	props := info.Properties

	switch {
	case strings.HasSuffix(name, "_button"):
		if props["powered"] == "true" {
			if IsProjectileSensitiveButton(state) && c.hasProjectileInButton(x, y, z) {
				c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, ButtonTickDelay(state))
				return
			}
			if nextState, ok := withStateProperty(state, "powered", "false"); ok {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}

	case strings.HasSuffix(name, "_pressure_plate"):
		count := c.countEntitiesOnPlate(x, y, z)
		if count > 0 {
			// Entities are still standing on the plate; update level and reschedule.
			subChanged, subRes := c.UpdatePressurePlateEntities(x, y, z, count)
			if subChanged {
				res.merge(subRes)
			}
			return
		}
		var nextState uint16
		var valid bool
		if name == "minecraft:light_weighted_pressure_plate" || name == "minecraft:heavy_weighted_pressure_plate" {
			if props["power"] != "0" {
				nextState, valid = withStateProperty(state, "power", "0")
			}
		} else if props["powered"] == "true" {
			nextState, valid = withStateProperty(state, "powered", "false")
		}
		if valid && c.setBlockRecorded(x, y, z, nextState, res) {
			c.propagateRedstoneAround(x, y, z, state, nextState, res)
		}

	case name == "minecraft:redstone_lamp":
		if props["lit"] == "true" && !c.IsBlockPowered(x, y, z) {
			if nextState, ok := withStateProperty(state, "lit", "false"); ok {
				c.setBlockRecorded(x, y, z, nextState, res)
			}
		}

	case name == "minecraft:observer":
		c.stepObserverUpdate(x, y, z, state, info, res)

	case name == "minecraft:target":
		if props["power"] != "0" {
			if nextState, ok := withStateProperty(state, "power", "0"); ok {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}

	case strings.HasSuffix(name, "lightning_rod"):
		if props["powered"] == "true" {
			if nextState, ok := withStateProperty(state, "powered", "false"); ok {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}

	case name == "minecraft:tripwire":
		c.stepTripwireUpdate(x, y, z, state, info, res)

	case name == "minecraft:tripwire_hook":
		c.stepTripwireHookUpdate(x, y, z, state, info, res)

	case name == "minecraft:piston" || name == "minecraft:sticky_piston":
		c.stepPistonUpdate(x, y, z, state, info, res)

	case name == "minecraft:repeater":
		locked := c.isRepeaterLockedAt(x, y, z, props["facing"])
		wantLockedStr := "false"
		if locked {
			wantLockedStr = "true"
		}
		curState := state
		if props["locked"] != wantLockedStr {
			if s2, ok := withStateProperty(curState, "locked", wantLockedStr); ok {
				if c.setBlockRecorded(x, y, z, s2, res) {
					curState = s2
				}
			}
		}
		if locked {
			return
		}
		wasPowered := props["powered"] == "true"
		shouldTurnOn := c.repeaterInputSignal(x, y, z, props["facing"]) > 0
		if wasPowered && !shouldTurnOn {
			if s2, ok := withStateProperty(curState, "powered", "false"); ok {
				if c.setBlockRecorded(x, y, z, s2, res) {
					c.propagateRedstoneAround(x, y, z, curState, s2, res)
				}
			}
		} else if !wasPowered {
			if s2, ok := withStateProperty(curState, "powered", "true"); ok {
				if c.setBlockRecorded(x, y, z, s2, res) {
					c.propagateRedstoneAround(x, y, z, curState, s2, res)
				}
			}
			// If the input pulse already ended before this tick fired, schedule the turn-off tick
			// with TickPriorityVeryHigh (-2), matching DiodeBlock.tick in vanilla 26.1.2.
			if !shouldTurnOn {
				c.ScheduleBlockUpdateWithPriority(x, y, z, UpdateRedstone, RepeaterDelayTicks(curState), TickPriorityVeryHigh)
			}
		}

	case name == "minecraft:comparator":
		out := c.computeComparatorOutput(x, y, z, info)
		wantPowered := "false"
		if out > 0 {
			wantPowered = "true"
		}
		curState := state
		if props["powered"] != wantPowered {
			if s2, ok := withStateProperty(curState, "powered", wantPowered); ok {
				if c.setBlockRecorded(x, y, z, s2, res) {
					curState = s2
				}
			}
		}
		c.propagateRedstoneAround(x, y, z, state, curState, res)

	case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
		if c.evaluateRedstoneTorchAt(x, y, z, state, info, res) {
			newState := c.GetBlock(x, y, z)
			c.propagateRedstoneAround(x, y, z, state, newState, res)
		}

	case name == "minecraft:dispenser" || name == "minecraft:dropper":
		c.fireDispenserAt(x, y, z, name == "minecraft:dropper")

	case name == "minecraft:crafter":
		c.fireCrafterAt(x, y, z)

	case IsCommandBlockName(name):
		c.stepCommandBlockUpdate(x, y, z, state, info, res)
	}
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
		for _, wp := range wireChanged {
			allSeeds = append(allSeeds, wp)
			if wp.Y > MinY {
				allSeeds = append(allSeeds, BlockPos{X: wp.X, Y: wp.Y - 1, Z: wp.Z})
			}
		}

		candidates := c.collectMechanismCandidates(allSeeds)
		var nextSeeds []BlockPos

		for _, pos := range candidates {
			if pos.Y < MinY || pos.Y >= MinY+WorldHeight {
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

func (c *Cache) evaluateNoteBlockRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsBlockPowered(x, y, z)
	wasPowered := info.Properties["powered"] == "true"
	wantInst := c.ResolveNoteBlockInstrumentAt(x, y, z)
	if powered == wasPowered && info.Properties["instrument"] == wantInst {
		return
	}
	wantPowered := "false"
	if powered {
		wantPowered = "true"
	}
	nextState, ok := nameToStateID("minecraft:note_block", map[string]string{
		"instrument": wantInst,
		"note":       info.Properties["note"],
		"powered":    wantPowered,
	})
	if !ok {
		return
	}
	if !wasPowered && powered {
		c.setBlockRecorded(x, y, z, nextState, res)
		c.PlayNoteBlockAt(x, y, z)
		return
	}
	c.setBlockRecorded(x, y, z, nextState, res)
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
			if ny < MinY || ny >= MinY+WorldHeight {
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
	aboveBlocked := y+1 < MinY+WorldHeight && isConductiveSolidBlock(c.GetBlock(x, y+1, z))

	for _, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := c.GetBlock(nx, y, nz)
		if isBlockNamed(horizState, "minecraft:redstone_wire") {
			out[n] = BlockPos{X: nx, Y: y, Z: nz}
			n++
		}
		// Step up to (nx, y+1, nz) if not blocked above (x, y, z).
		if !aboveBlocked && y+1 < MinY+WorldHeight {
			if isBlockNamed(c.GetBlock(nx, y+1, nz), "minecraft:redstone_wire") {
				out[n] = BlockPos{X: nx, Y: y + 1, Z: nz}
				n++
			}
		}
		// Step down to (nx, y-1, nz) if (nx, y, nz) is not a solid conductive block.
		if y > MinY && !isConductiveSolidBlock(horizState) {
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
		if ny < MinY || ny >= MinY+WorldHeight {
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
	aboveBlocked := y+1 < MinY+WorldHeight && isConductiveSolidBlock(c.GetBlock(x, y+1, z))
	conns := [4]string{"none", "none", "none", "none"}

	for i, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := c.GetBlock(nx, y, nz)

		if !aboveBlocked && y+1 < MinY+WorldHeight && isBlockNamed(c.GetBlock(nx, y+1, nz), "minecraft:redstone_wire") {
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
		if !isConductiveSolidBlock(horizState) && y > MinY && isBlockNamed(c.GetBlock(nx, y-1, nz), "minecraft:redstone_wire") {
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
	add := func(p BlockPos) {
		if p.Y < MinY || p.Y >= MinY+WorldHeight || seen[p] {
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

func (c *Cache) isTorchSupportPowered(x, y, z int, info stateName) bool {
	var sup BlockPos
	if info.Name == "minecraft:redstone_wall_torch" {
		var ok bool
		sup, ok = wallSupportPos(x, y, z, info.Name, info.Properties)
		if !ok {
			return false
		}
	} else {
		sup = BlockPos{X: x, Y: y - 1, Z: z}
	}
	if sup.Y < MinY || sup.Y >= MinY+WorldHeight {
		return false
	}
	// If the support block itself emits signal into the torch (e.g. a target block,
	// daylight detector, or jukebox), the torch is inverted.
	if c.emittedSignalFromSource(sup.X, sup.Y, sup.Z, x, y, z, false, false) > 0 {
		return true
	}
	// Check if the support block receives power from any neighbor OTHER than this torch.
	return c.bestNeighborSignalExcluding(sup.X, sup.Y, sup.Z, BlockPos{X: x, Y: y, Z: z}, true) > 0
}

func (c *Cache) evaluateRedstoneTorchAt(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) bool {
	wantLit := !c.isTorchSupportPowered(x, y, z, info)
	curLit := info.Properties["lit"] == "true"
	if wantLit == curLit {
		return false
	}
	if wantLit && c.IsRedstoneTorchBurnedOutAt(x, y, z) {
		if !c.HasPendingBlockUpdate(x, y, z, UpdateRedstone) {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay)
		}
		return false
	}
	litStr := "false"
	if wantLit {
		litStr = "true"
	}
	nextState, ok := withStateProperty(state, "lit", litStr)
	if !ok {
		return false
	}
	if !c.setBlockRecorded(x, y, z, nextState, res) {
		return false
	}
	if !wantLit {
		if _, burnedOut := c.RecordRedstoneTorchToggleAt(x, y, z); burnedOut {
			c.RescheduleBlockUpdateWithPriority(x, y, z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay, TickPriorityNormal)
		}
	}
	return true
}

func (c *Cache) repeaterInputSignal(x, y, z int, facing string) int {
	inDX, inDZ := RepeaterInputOffset(facing)
	ix, iy, iz := x+inDX, y, z+inDZ
	if iy < MinY || iy >= MinY+WorldHeight {
		return 0
	}
	inState := c.GetBlock(ix, iy, iz)
	if isBlockNamed(inState, "minecraft:redstone_wire") {
		if info, ok := stateByID(inState); ok {
			p, _ := strconv.Atoi(info.Properties["power"])
			return clampPower(p)
		}
	}
	return c.signalFromNeighborExcluding(ix, iy, iz, x, y, z, BlockPos{X: x, Y: y, Z: z}, true)
}

func (c *Cache) isRepeaterLockedAt(x, y, z int, facing string) bool {
	for _, d := range cardinalDirs {
		// Check only the two sides perpendicular to the repeater's facing axis.
		if d.name == facing || d.opposite == facing {
			continue
		}
		sx, sz := x+d.dx, z+d.dz
		sState := c.GetBlock(sx, y, sz)
		sInfo, ok := stateByID(sState)
		if !ok || (sInfo.Name != "minecraft:repeater" && sInfo.Name != "minecraft:comparator") {
			continue
		}
		if sInfo.Properties["powered"] != "true" {
			continue
		}
		outDX, outDZ := RepeaterOutputOffset(sInfo.Properties["facing"])
		if sx+outDX == x && sz+outDZ == z {
			return true
		}
	}
	return false
}

func (c *Cache) evaluateRepeaterOnNeighbor(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	facing := info.Properties["facing"]
	locked := c.isRepeaterLockedAt(x, y, z, facing)
	wantLocked := "false"
	if locked {
		wantLocked = "true"
	}
	curState := state
	if info.Properties["locked"] != wantLocked {
		if nextSt, ok := withStateProperty(curState, "locked", wantLocked); ok {
			if c.setBlockRecorded(x, y, z, nextSt, res) {
				curState = nextSt
			}
		}
	}
	if locked {
		return
	}
	isPowered := info.Properties["powered"] == "true"
	shouldTurnOn := c.repeaterInputSignal(x, y, z, facing) > 0
	if isPowered != shouldTurnOn {
		c.ScheduleBlockUpdateWithPriority(x, y, z, UpdateRedstone, RepeaterDelayTicks(curState), c.RepeaterTickPriority(x, y, z, curState))
	}
}

func (c *Cache) evaluateDoorRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	half := info.Properties["half"]
	lowerY := y
	upperY := y + 1
	if half == "upper" {
		lowerY = y - 1
		upperY = y
	}
	if lowerY < MinY || upperY >= MinY+WorldHeight {
		return
	}
	powered := c.IsBlockPowered(x, lowerY, z) || c.IsBlockPowered(x, upperY, z)
	wantPowered := "false"
	if powered {
		wantPowered = "true"
	}
	if info.Properties["powered"] == wantPowered {
		return
	}
	wantOpen := wantPowered
	c.setDoorOpenAndPowered(x, y, z, info, wantOpen, wantPowered, res)
}

func (c *Cache) setDoorOpenAndPowered(x, y, z int, info stateName, openStr, poweredStr string, res *BlockUpdateResult) {
	lowerY := y
	upperY := y + 1
	if info.Properties["half"] == "upper" {
		lowerY = y - 1
		upperY = y
	}
	for _, dy := range []int{lowerY, upperY} {
		if dy < MinY || dy >= MinY+WorldHeight {
			continue
		}
		st := c.GetBlock(x, dy, z)
		dInfo, ok := stateByID(st)
		if !ok || dInfo.Name != info.Name {
			continue
		}
		s1, ok1 := withStateProperty(st, "open", openStr)
		if !ok1 {
			continue
		}
		s2, ok2 := withStateProperty(s1, "powered", poweredStr)
		if !ok2 {
			continue
		}
		c.setBlockRecorded(x, dy, z, s2, res)
	}
}

func (c *Cache) evaluateTrapdoorRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsBlockPowered(x, y, z)
	wantPowered := "false"
	if powered {
		wantPowered = "true"
	}
	if info.Properties["powered"] == wantPowered {
		return
	}
	s1, ok1 := withStateProperty(state, "powered", wantPowered)
	if !ok1 {
		return
	}
	s2, ok2 := withStateProperty(s1, "open", wantPowered)
	if !ok2 {
		return
	}
	c.setBlockRecorded(x, y, z, s2, res)
}

// ComputeTargetBlockHitPower calculates the redstone signal strength (1..15)
// emitted by a `minecraft:target` block when hit on `face` at coordinates
// (hitX, hitY, hitZ), matching vanilla TargetBlock.getRedstoneStrength.
func ComputeTargetBlockHitPower(face string, hitX, hitY, hitZ float64) int {
	fx := hitX - math.Floor(hitX)
	fy := hitY - math.Floor(hitY)
	fz := hitZ - math.Floor(hitZ)
	// Handle exact 1.0 boundary when local [0..1] coordinates are passed.
	if hitX == 1.0 {
		fx = 1.0
	}
	if hitY == 1.0 {
		fy = 1.0
	}
	if hitZ == 1.0 {
		fz = 1.0
	}
	dx := math.Abs(fx - 0.5)
	dy := math.Abs(fy - 0.5)
	dz := math.Abs(fz - 0.5)

	var maxDist float64
	switch face {
	case "up", "down":
		maxDist = math.Max(dx, dz)
	case "north", "south":
		maxDist = math.Max(dx, dy)
	case "east", "west":
		maxDist = math.Max(dy, dz)
	default:
		maxDist = math.Max(dx, math.Max(dy, dz))
	}

	norm := (0.5 - maxDist) / 0.5
	if norm < 0 {
		norm = 0
	} else if norm > 1 {
		norm = 1
	}
	power := int(math.Ceil(15.0 * norm))
	if power < 1 {
		power = 1
	}
	if power > MaxRedstonePower {
		power = MaxRedstonePower
	}
	return power
}

// HitTargetBlock applies a projectile hit to a `minecraft:target` block at
// (x, y, z), setting its `power` property to 1..15 based on accuracy toward the
// face center and scheduling reset to 0 after 20 ticks (for arrows/tridents,
// isPersistentProjectile=true) or 8 ticks (for other projectiles).
func (c *Cache) HitTargetBlock(x, y, z int, face string, hitX, hitY, hitZ float64, isPersistentProjectile bool) (int, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return 0, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:target" {
		return 0, res
	}
	power := ComputeTargetBlockHitPower(face, hitX, hitY, hitZ)
	nextState, ok := withStateProperty(state, "power", strconv.Itoa(power))
	if !ok {
		return 0, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
	}
	delay := TargetBlockProjectileTickDelay
	if isPersistentProjectile {
		delay = TargetBlockArrowTickDelay
	}
	c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, delay)
	return power, res
}

// StrikeLightningRod powers a `minecraft:lightning_rod` at (x, y, z) to signal
// strength 15 for LightningRodTickDelay (8) game ticks and propagates redstone
// updates around the rod and its attached support block.
func (c *Cache) StrikeLightningRod(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "lightning_rod") {
		return false, res
	}
	nextState, ok := withStateProperty(state, "powered", "true")
	if !ok {
		return false, res
	}
	changed := c.setBlockRecorded(x, y, z, nextState, &res)
	if changed {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
	}
	c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, LightningRodTickDelay)
	return changed, res
}

// FindNearestLightningRod searches loaded chunks within `radius` (defaulting to
// LightningRodRedirectRadius = 128 when radius <= 0) of (centerX, centerY, centerZ)
// for the nearest `minecraft:lightning_rod`.
func (c *Cache) FindNearestLightningRod(centerX, centerY, centerZ, radius int) (BlockPos, bool) {
	if c == nil {
		return BlockPos{}, false
	}
	if radius <= 0 {
		radius = LightningRodRedirectRadius
	}
	// Ensure center chunk is loaded if nothing is resident yet.
	_ = c.GetBlock(centerX, maxInt(c.minY(), minInt(c.maxY()-1, centerY)), centerZ)

	minX, maxX := centerX-radius, centerX+radius
	minY, maxY := maxInt(c.minY(), centerY-radius), minInt(c.maxY()-1, centerY+radius)
	minZ, maxZ := centerZ-radius, centerZ+radius
	minCX, maxCX := int32(minX>>4), int32(maxX>>4)
	minCZ, maxCZ := int32(minZ>>4), int32(maxZ>>4)

	c.mu.Lock()
	candidates := make([]*Chunk, 0, len(c.chunks))
	for key, ch := range c.chunks {
		if ch != nil && key[0] >= minCX && key[0] <= maxCX && key[1] >= minCZ && key[1] <= maxCZ {
			candidates = append(candidates, ch)
		}
	}
	c.mu.Unlock()

	bestDistSq := radius*radius + 1
	var bestPos BlockPos
	found := false

	for _, ch := range candidates {
		chunkBaseX := int(ch.X) * 16
		chunkBaseZ := int(ch.Z) * 16
		x0 := maxInt(minX, chunkBaseX)
		x1 := minInt(maxX, chunkBaseX+15)
		z0 := maxInt(minZ, chunkBaseZ)
		z1 := minInt(maxZ, chunkBaseZ+15)

		ch.mu.RLock()
		for y := minY; y <= maxY; y++ {
			for z := z0; z <= z1; z++ {
				for x := x0; x <= x1; x++ {
					st := ch.getBlock(x, y, z)
					if st == StateAir || !IsLightningRodBlock(st) {
						continue
					}
					dx := x - centerX
					dy := y - centerY
					dz := z - centerZ
					distSq := dx*dx + dy*dy + dz*dz
					if distSq <= radius*radius && (!found || distSq < bestDistSq || (distSq == bestDistSq && y > bestPos.Y)) {
						bestDistSq = distSq
						bestPos = BlockPos{X: x, Y: y, Z: z}
						found = true
					}
				}
			}
		}
		ch.mu.RUnlock()
	}
	return bestPos, found
}

// DaylightContextProvider supplies the current world time of day and weather
// flags for daylight detector evaluation.
type DaylightContextProvider func() (timeOfDay int64, isRaining, isThundering bool)

var (
	daylightProviderMu sync.RWMutex
	daylightProvider   DaylightContextProvider
)

// SetDaylightContextProvider registers an optional callback for reading world
// time and weather when evaluating daylight detectors.
func (c *Cache) SetDaylightContextProvider(fn DaylightContextProvider) {
	if c != nil {
		if fn == nil {
			daylightContextProviders.Delete(c)
		} else {
			daylightContextProviders.Store(c, fn)
		}
	}
	daylightProviderMu.Lock()
	daylightProvider = fn
	daylightProviderMu.Unlock()
}

// ComputeDaylightDetectorSignal calculates the output power (0..15) of a
// `minecraft:daylight_detector` given sky light (0..15), timeOfDay (ticks),
// weather flags, and inverted mode, matching vanilla DaylightDetectorBlock.
func ComputeDaylightDetectorSignal(skyLight int, timeOfDay int64, isRaining, isThundering, inverted bool) int {
	skyLight = clampPower(skyLight)
	t := ((timeOfDay % 24000) + 24000) % 24000
	d := float64(t)/24000.0 - 0.25
	if d < 0 {
		d += 1.0
	}
	if d > 1 {
		d -= math.Floor(d)
	}
	e := 0.5 - math.Cos(d*math.Pi)/2.0
	timeFrac := (d*2.0 + e) / 3.0
	sunAngle := timeFrac * (math.Pi * 2.0)

	rainFactor := 1.0
	if isRaining || isThundering {
		rainFactor = 1.0 - 5.0/16.0
	}
	thunderFactor := 1.0
	if isThundering {
		thunderFactor = 1.0 - 5.0/16.0
	}
	cosClamped := math.Cos(sunAngle)
	if cosClamped < -0.25 {
		cosClamped = -0.25
	} else if cosClamped > 0.25 {
		cosClamped = 0.25
	}
	fBright := 0.5 + 2.0*cosClamped
	skyDarken := int((1.0 - fBright*rainFactor*thunderFactor) * 11.0)

	i := skyLight - skyDarken
	if inverted {
		return clampPower(15 - i)
	}
	if i > 0 {
		targetAngle := 0.0
		if sunAngle >= math.Pi {
			targetAngle = math.Pi * 2.0
		}
		adjAngle := sunAngle + (targetAngle-sunAngle)*0.2
		i = int(math.Round(float64(i) * math.Cos(adjAngle)))
	}
	return clampPower(i)
}

func (c *Cache) skyLightAt(x, y, z int) int {
	if c == nil || !c.DimensionType().HasSkylight {
		return 0
	}
	if y < c.minY() || y >= c.maxY() {
		return MaxRedstonePower
	}
	cx, cz := int32(x>>4), int32(z>>4)
	ch, err := c.chunkAtErr(cx, cz)
	if err != nil || ch == nil {
		return MaxRedstonePower
	}
	ch.mu.RLock()
	defer ch.mu.RUnlock()
	if ch.lightReady && !ch.noSkylight {
		return int(ch.getLight(false, x&15, y, z&15))
	}
	sky := MaxRedstonePower
	for sy := c.maxY() - 1; sy > y; sy-- {
		st := ch.getBlock(x, sy, z)
		if st == StateAir {
			continue
		}
		op := int(lightOpacity(st))
		if op >= MaxRedstonePower {
			return 0
		}
		sky -= op
		if sky <= 0 {
			return 0
		}
	}
	return clampPower(sky)
}

func (c *Cache) currentDaylightContext() (int64, bool, bool) {
	if c != nil {
		if v, ok := daylightContextProviders.Load(c); ok && v != nil {
			if fn, ok := v.(DaylightContextProvider); ok && fn != nil {
				return fn()
			}
		}
	}
	daylightProviderMu.RLock()
	fn := daylightProvider
	daylightProviderMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return 6000, false, false
}

// UpdateDaylightDetectorsInColumn refreshes all `minecraft:daylight_detector`
// blocks in the vertical column (x, z) using the cache's current sky light,
// world time, and weather context.
func (c *Cache) UpdateDaylightDetectorsInColumn(x, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || !c.DimensionType().HasSkylight {
		return res
	}
	timeOfDay, isRaining, isThundering := c.currentDaylightContext()
	for y := c.minY(); y < c.maxY(); y++ {
		if isBlockNamed(c.GetBlock(x, y, z), "minecraft:daylight_detector") {
			_, sub := c.UpdateDaylightDetectorAt(x, y, z, timeOfDay, isRaining, isThundering)
			res.merge(sub)
		}
	}
	return res
}

// UpdateDaylightDetectorAt recalculates and updates the `power` property of a
// `minecraft:daylight_detector` at (x, y, z) using the given sky time and weather.
func (c *Cache) UpdateDaylightDetectorAt(x, y, z int, timeOfDay int64, isRaining, isThundering bool) (int, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return 0, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:daylight_detector" {
		return 0, res
	}
	if !c.DimensionType().HasSkylight {
		return 0, res
	}
	inverted := info.Properties["inverted"] == "true"
	skyLight := c.skyLightAt(x, y, z)
	power := ComputeDaylightDetectorSignal(skyLight, timeOfDay, isRaining, isThundering, inverted)
	curPower, _ := strconv.Atoi(info.Properties["power"])
	if curPower != power {
		if nextState, ok := withStateProperty(state, "power", strconv.Itoa(power)); ok {
			if c.setBlockRecorded(x, y, z, nextState, &res) {
				c.propagateRedstoneAround(x, y, z, state, nextState, &res)
			}
		}
	}
	return power, res
}

// ToggleDaylightDetector toggles the `inverted` property on a
// `minecraft:daylight_detector` at (x, y, z) and immediately recalculates its
// emitted signal.
func (c *Cache) ToggleDaylightDetector(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:daylight_detector" {
		return false, res
	}
	nextInverted := "true"
	invertedBool := true
	if info.Properties["inverted"] == "true" {
		nextInverted = "false"
		invertedBool = false
	}
	nextState, ok := withStateProperty(state, "inverted", nextInverted)
	if !ok {
		return false, res
	}
	if c.DimensionType().HasSkylight {
		timeOfDay, isRaining, isThundering := c.currentDaylightContext()
		skyLight := c.skyLightAt(x, y, z)
		power := ComputeDaylightDetectorSignal(skyLight, timeOfDay, isRaining, isThundering, invertedBool)
		if s2, ok := withStateProperty(nextState, "power", strconv.Itoa(power)); ok {
			nextState = s2
		}
	} else {
		if s2, ok := withStateProperty(nextState, "power", "0"); ok {
			nextState = s2
		}
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, state, nextState, &res)
		return true, res
	}
	return false, res
}

// TripwireEntityCheckFunc reports whether at least one non-spectator entity
// capable of triggering tripwire currently intersects the tripwire block at (x, y, z).
type TripwireEntityCheckFunc func(x, y, z int) bool

var (
	tripwireEntityMu    sync.RWMutex
	tripwireEntityCheck TripwireEntityCheckFunc
)

// SetTripwireEntityCheck registers an optional callback used when a tripwire's
// scheduled tick re-evaluates whether entities are still standing on it.
func (c *Cache) SetTripwireEntityCheck(fn TripwireEntityCheckFunc) {
	if c != nil {
		if fn == nil {
			tripwireEntityChecks.Delete(c)
		} else {
			tripwireEntityChecks.Store(c, fn)
		}
	}
	tripwireEntityMu.Lock()
	tripwireEntityCheck = fn
	tripwireEntityMu.Unlock()
}

func (c *Cache) hasEntityOnTripwire(x, y, z int) bool {
	if c != nil {
		if v, ok := tripwireEntityChecks.Load(c); ok && v != nil {
			if fn, ok := v.(TripwireEntityCheckFunc); ok && fn != nil {
				return fn(x, y, z)
			}
		}
	}
	tripwireEntityMu.RLock()
	fn := tripwireEntityCheck
	tripwireEntityMu.RUnlock()
	if fn != nil {
		return fn(x, y, z)
	}
	return false
}

func (c *Cache) updateTripwireHorizontalConnections(x, y, z int, res *BlockUpdateResult) {
	if y < MinY || y >= MinY+WorldHeight {
		return
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		return
	}
	cur := state
	for _, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		nState := c.GetBlock(nx, y, nz)
		nInfo, nOK := stateByID(nState)
		connected := false
		if nOK {
			if nInfo.Name == "minecraft:tripwire" {
				connected = true
			} else if nInfo.Name == "minecraft:tripwire_hook" && nInfo.Properties["facing"] == d.opposite {
				connected = true
			}
		}
		want := "false"
		if connected {
			want = "true"
		}
		if nextSt, ok := withStateProperty(cur, d.name, want); ok {
			cur = nextSt
		}
	}
	if cur != state {
		c.setBlockRecorded(x, y, z, cur, res)
	}
}

func (c *Cache) recalculateTripwireLineFromHook(hx, hy, hz int, forcePulse bool, res *BlockUpdateResult) {
	if hy < MinY || hy >= MinY+WorldHeight {
		return
	}
	hookState := c.GetBlock(hx, hy, hz)
	hookInfo, ok := stateByID(hookState)
	if !ok || hookInfo.Name != "minecraft:tripwire_hook" {
		return
	}
	facing := hookInfo.Properties["facing"]
	dx, dz := 0, 0
	for _, d := range cardinalDirs {
		if d.name == facing {
			dx, dz = d.dx, d.dz
			break
		}
	}
	if dx == 0 && dz == 0 {
		return
	}
	oppFacing := oppositeDirection(facing)

	var wirePositions []BlockPos
	var partnerPos *BlockPos
	var partnerState uint16
	linePowered := forcePulse

	for dist := 1; dist <= MaxTripwireDistance; dist++ {
		wx, wz := hx+dx*dist, hz+dz*dist
		st := c.GetBlock(wx, hy, wz)
		info, ok := stateByID(st)
		if !ok {
			break
		}
		if info.Name == "minecraft:tripwire_hook" {
			if info.Properties["facing"] == oppFacing && dist >= 2 {
				pos := BlockPos{X: wx, Y: hy, Z: wz}
				partnerPos = &pos
				partnerState = st
			}
			break
		}
		if info.Name == "minecraft:tripwire" {
			wirePositions = append(wirePositions, BlockPos{X: wx, Y: hy, Z: wz})
			if info.Properties["disarmed"] != "true" && info.Properties["powered"] == "true" {
				linePowered = true
			}
			continue
		}
		break
	}

	nextAttached := partnerPos != nil
	nextPowered := (nextAttached && linePowered) || (forcePulse && hookInfo.Properties["attached"] == "true")
	if forcePulse {
		nextAttached = false
	}

	attachedStr := "false"
	if nextAttached {
		attachedStr = "true"
	}
	poweredStr := "false"
	if nextPowered {
		poweredStr = "true"
	}

	applyHookState := func(x, y, z int, origState uint16) {
		cur := origState
		if s1, ok := withStateProperty(cur, "attached", attachedStr); ok {
			cur = s1
		}
		if s2, ok := withStateProperty(cur, "powered", poweredStr); ok {
			cur = s2
		}
		if cur != origState {
			if c.setBlockRecorded(x, y, z, cur, res) {
				c.propagateRedstoneAround(x, y, z, origState, cur, res)
			}
		}
		if nextPowered {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
		}
	}

	applyHookState(hx, hy, hz, hookState)
	if partnerPos != nil {
		applyHookState(partnerPos.X, partnerPos.Y, partnerPos.Z, partnerState)
	}

	for _, wp := range wirePositions {
		wSt := c.GetBlock(wp.X, wp.Y, wp.Z)
		if !isBlockNamed(wSt, "minecraft:tripwire") {
			continue
		}
		if nextW, ok := withStateProperty(wSt, "attached", attachedStr); ok && nextW != wSt {
			c.setBlockRecorded(wp.X, wp.Y, wp.Z, nextW, res)
		}
		c.updateTripwireHorizontalConnections(wp.X, wp.Y, wp.Z, res)
	}
}

func (c *Cache) recalculateTripwireAround(x, y, z int, oldState, newState uint16, res *BlockUpdateResult) {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return
	}
	oldInfo, oldOK := stateByID(oldState)
	newInfo, newOK := stateByID(newState)
	wasTripwire := oldOK && (oldInfo.Name == "minecraft:tripwire" || oldInfo.Name == "minecraft:tripwire_hook")
	isTripwire := newOK && (newInfo.Name == "minecraft:tripwire" || newInfo.Name == "minecraft:tripwire_hook")
	if !wasTripwire && !isTripwire {
		return
	}

	if newOK && newInfo.Name == "minecraft:tripwire" {
		c.updateTripwireHorizontalConnections(x, y, z, res)
	}
	for _, d := range cardinalDirs {
		c.updateTripwireHorizontalConnections(x+d.dx, y, z+d.dz, res)
	}

	// Check if an attached, non-disarmed tripwire was broken without shears.
	forcePulse := oldOK && oldInfo.Name == "minecraft:tripwire" &&
		(!newOK || newInfo.Name != "minecraft:tripwire") &&
		oldInfo.Properties["attached"] == "true" &&
		oldInfo.Properties["disarmed"] != "true"

	if newOK && newInfo.Name == "minecraft:tripwire_hook" {
		c.recalculateTripwireLineFromHook(x, y, z, false, res)
	}
	if oldOK && oldInfo.Name == "minecraft:tripwire_hook" && (!newOK || newInfo.Name != "minecraft:tripwire_hook") {
		facing := oldInfo.Properties["facing"]
		for _, d := range cardinalDirs {
			if d.name == facing {
				for dist := 1; dist <= MaxTripwireDistance; dist++ {
					wx, wz := x+d.dx*dist, z+d.dz*dist
					st := c.GetBlock(wx, y, wz)
					info, ok := stateByID(st)
					if !ok {
						break
					}
					if info.Name == "minecraft:tripwire" {
						if nextW, ok := withStateProperty(st, "attached", "false"); ok && nextW != st {
							c.setBlockRecorded(wx, y, wz, nextW, res)
						}
						c.updateTripwireHorizontalConnections(wx, y, wz, res)
						continue
					}
					if info.Name == "minecraft:tripwire_hook" && info.Properties["facing"] == d.opposite {
						c.recalculateTripwireLineFromHook(wx, y, wz, false, res)
					}
					break
				}
			}
		}
	}

	// Scan in all 4 cardinal directions up to MaxTripwireDistance for hooks facing toward (x, y, z).
	for _, d := range cardinalDirs {
		for dist := 1; dist <= MaxTripwireDistance; dist++ {
			hx, hz := x+d.dx*dist, z+d.dz*dist
			st := c.GetBlock(hx, y, hz)
			info, ok := stateByID(st)
			if !ok {
				break
			}
			if info.Name == "minecraft:tripwire_hook" {
				if info.Properties["facing"] == d.opposite {
					c.recalculateTripwireLineFromHook(hx, y, hz, forcePulse, res)
				}
				break
			}
			if info.Name != "minecraft:tripwire" {
				break
			}
		}
	}
}

// StepOnTripwire activates the `minecraft:tripwire` at (x, y, z) when an entity
// steps into its bounding box, powering any attached `minecraft:tripwire_hook`
// pair and scheduling a 10-tick re-evaluation.
func (c *Cache) StepOnTripwire(x, y, z int) (bool, BlockUpdateResult) {
	return c.UpdateTripwireEntities(x, y, z, true)
}

// UpdateTripwireEntities updates a `minecraft:tripwire` at (x, y, z) based on
// whether entities currently intersect it (`hasEntities`), propagating power to
// any attached `minecraft:tripwire_hook` pair.
func (c *Cache) UpdateTripwireEntities(x, y, z int, hasEntities bool) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		return false, res
	}
	wantPowered := "false"
	if hasEntities {
		wantPowered = "true"
	}
	changed := false
	curState := state
	if info.Properties["powered"] != wantPowered {
		if nextState, ok := withStateProperty(state, "powered", wantPowered); ok {
			if c.setBlockRecorded(x, y, z, nextState, &res) {
				curState = nextState
				changed = true
				c.propagateRedstoneAround(x, y, z, state, nextState, &res)
			}
		}
	}
	if hasEntities {
		c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
	}
	c.recalculateTripwireAround(x, y, z, state, curState, &res)
	return changed, res
}

// BreakTripwireAt breaks a `minecraft:tripwire` at (x, y, z). When `withShears`
// is true, the tripwire is disarmed (`disarmed="true"`) prior to removal so that
// attached tripwire hooks detach silently without emitting a 10-tick redstone
// pulse. When `withShears` is false, attached hooks emit a 10-tick pulse.
func (c *Cache) BreakTripwireAt(x, y, z int, withShears bool) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:tripwire" {
		_, res = c.BreakBlockWithUpdates(x, y, z)
		return res
	}
	if withShears {
		if disarmedState, ok := withStateProperty(state, "disarmed", "true"); ok {
			c.SetBlock(x, y, z, disarmedState)
		}
	}
	_, res = c.BreakBlockWithUpdates(x, y, z)
	return res
}

func (c *Cache) stepTripwireUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if info.Properties["powered"] != "true" {
		return
	}
	if c.hasEntityOnTripwire(x, y, z) {
		c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, TripwireTickDelay)
		return
	}
	if nextState, ok := withStateProperty(state, "powered", "false"); ok {
		if c.setBlockRecorded(x, y, z, nextState, res) {
			c.propagateRedstoneAround(x, y, z, state, nextState, res)
			c.recalculateTripwireAround(x, y, z, state, nextState, res)
		}
	}
}

func (c *Cache) stepTripwireHookUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if info.Properties["attached"] != "true" {
		if info.Properties["powered"] == "true" {
			if nextState, ok := withStateProperty(state, "powered", "false"); ok {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}
		return
	}
	c.recalculateTripwireLineFromHook(x, y, z, false, res)
}

func isPistonDestroyOnPush(state uint16) bool {
	if isAirState(state) {
		return true
	}
	if _, _, isFluid := isStandaloneFluidBlock(state); isFluid || IsBubbleColumnBlock(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	if isPlantRequiringSoil(name) || isLeafBlock(state) || IsCopperGolemStatueBlock(state) {
		return true
	}
	if strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_bed") ||
		strings.HasSuffix(name, "_candle") || strings.HasSuffix(name, "_amethyst_bud") ||
		strings.HasSuffix(name, "_coral_fan") || strings.HasSuffix(name, "_coral_wall_fan") ||
		(strings.HasSuffix(name, "_head") && name != "minecraft:piston_head") ||
		strings.HasSuffix(name, "_skull") ||
		(strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor")) ||
		strings.HasSuffix(name, "shulker_box") ||
		strings.HasSuffix(name, "_lantern") ||
		strings.HasPrefix(name, "minecraft:potted_") ||
		IsCandleCakeBlockName(name) ||
		IsCoralPlantOrFloorFanName(name) {
		return true
	}
	switch name {
	case "minecraft:fire", "minecraft:soul_fire", "minecraft:cobweb", "minecraft:snow",
		"minecraft:moss_carpet", "minecraft:pale_moss_carpet",
		"minecraft:torch", "minecraft:wall_torch", "minecraft:soul_torch", "minecraft:soul_wall_torch",
		"minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:copper_torch", "minecraft:copper_wall_torch",
		"minecraft:redstone_wire", "minecraft:repeater", "minecraft:comparator",
		"minecraft:lever", "minecraft:tripwire", "minecraft:tripwire_hook",
		"minecraft:ladder", "minecraft:vine", "minecraft:glow_lichen", "minecraft:sculk_vein", "minecraft:resin_clump",
		"minecraft:tall_grass", "minecraft:large_fern", "minecraft:sunflower",
		"minecraft:lilac", "minecraft:rose_bush", "minecraft:peony", "minecraft:pitcher_plant", "minecraft:pitcher_crop",
		"minecraft:Chorus_plant", "minecraft:chorus_plant", "minecraft:chorus_flower",
		"minecraft:pointed_dripstone", "minecraft:hanging_roots", "minecraft:spore_blossom",
		"minecraft:cave_vines", "minecraft:cave_vines_plant",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:sugar_cane", "minecraft:cactus", "minecraft:cactus_flower", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass",
		"minecraft:bamboo", "minecraft:bamboo_sapling", "minecraft:mangrove_propagule", "minecraft:sea_pickle",
		"minecraft:cocoa", "minecraft:nether_wart", "minecraft:golden_dandelion",
		"minecraft:pumpkin", "minecraft:carved_pumpkin", "minecraft:jack_o_lantern", "minecraft:melon",
		"minecraft:flower_pot", "minecraft:candle", "minecraft:bell", "minecraft:dragon_egg",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel", "minecraft:structure_void",
		"minecraft:moss_block", "minecraft:pale_moss_block", "minecraft:pale_hanging_moss",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:big_dripleaf", "minecraft:big_dripleaf_stem", "minecraft:small_dripleaf",
		"minecraft:pink_petals", "minecraft:wildflowers", "minecraft:leaf_litter",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush", "minecraft:firefly_bush",
		"minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:decorated_pot", "minecraft:amethyst_cluster", "minecraft:budding_amethyst",
		"minecraft:lily_pad", "minecraft:lantern", "minecraft:soul_lantern",
		"minecraft:scaffolding", "minecraft:cake",
		"minecraft:frogspawn", "minecraft:turtle_egg":
		return true
	}
	return false
}

func canPistonPushBlock(state uint16) bool {
	if isAirState(state) {
		return false
	}
	if state == StateBedrock {
		return false
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
		return false
	}
	if strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_hanging_sign") || strings.HasSuffix(name, "_shelf") ||
		strings.HasSuffix(name, "shulker_box") {
		return false
	}
	if IsCopperChestBlock(state) || IsCopperGolemStatueBlock(state) {
		return false
	}
	switch name {
	case "minecraft:bedrock", "minecraft:obsidian", "minecraft:crying_obsidian",
		"minecraft:respawn_anchor", "minecraft:reinforced_deepslate",
		"minecraft:barrier", "minecraft:light", "minecraft:structure_block",
		"minecraft:test_block", "minecraft:test_instance_block",
		"minecraft:command_block", "minecraft:chain_command_block", "minecraft:repeating_command_block",
		"minecraft:jigsaw", "minecraft:end_portal_frame", "minecraft:end_portal",
		"minecraft:end_gateway", "minecraft:nether_portal",
		"minecraft:spawner", "minecraft:trial_spawner", "minecraft:vault",
		"minecraft:enchanting_table", "minecraft:ender_chest", "minecraft:beacon",
		"minecraft:conduit", "minecraft:lodestone", "minecraft:grindstone",
		"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:lectern", "minecraft:sculk_catalyst", "minecraft:sculk_shrieker",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor", "minecraft:creaking_heart",
		"minecraft:piston_head", "minecraft:moving_piston",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:hopper", "minecraft:dropper", "minecraft:dispenser",
		"minecraft:brewing_stand", "minecraft:jukebox", "minecraft:campfire",
		"minecraft:soul_campfire", "minecraft:chiseled_bookshelf", "minecraft:decorated_pot",
		"minecraft:crafter", "minecraft:bell", "minecraft:daylight_detector",
		"minecraft:beehive", "minecraft:bee_nest", "minecraft:Suspicious_sand",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		return info.Properties["extended"] != "true"
	}
	return true
}

// BlockStateIDByProperties resolves a block name and property map to its
// block state ID.
func BlockStateIDByProperties(name string, props map[string]string) (uint16, bool) {
	return nameToStateID(name, props)
}

// CalibratedSculkSensorInputPower returns the calibration redstone signal (0..15)
// entering the amethyst input side (`facing.getOpposite()`) of a
// `minecraft:calibrated_sculk_sensor` at (x, y, z), matching
// `CalibratedSculkSensorBlockEntity$VibrationUser.getBackSignal` in 26.1.2.jar
// (`level.getSignal(pos.relative(facing.getOpposite()), facing.getOpposite())`).
// When the returned value is 0, the calibrated sculk sensor accepts all
// vibration frequencies (1..15); when it is 1..15, only vibrations of that
// exact frequency are accepted.
func (c *Cache) CalibratedSculkSensorInputPower(x, y, z int) int {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return 0
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:calibrated_sculk_sensor" {
		return 0
	}
	facing := info.Properties["facing"]
	if facing == "" {
		facing = "north"
	}
	inDX, inDZ := RepeaterOutputOffset(facing)
	ix, iy, iz := x+inDX, y, z+inDZ
	if iy < MinY || iy >= MinY+WorldHeight {
		return 0
	}
	sig := c.signalFromNeighborExcluding(ix, iy, iz, x, y, z, BlockPos{X: x, Y: y, Z: z}, true)
	return clampPower(sig)
}

// ApplySculkSensorRedstoneState sets the block state of a `sculk_sensor` or
// `calibrated_sculk_sensor` at (x, y, z) to nextState and propagates redstone
// power and comparator updates to connected wires and mechanisms.
func (c *Cache) ApplySculkSensorRedstoneState(x, y, z int, nextState uint16) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false, res
	}
	oldState := c.GetBlock(x, y, z)
	if oldState == nextState {
		c.propagateRedstoneAround(x, y, z, oldState, nextState, &res)
		return false, res
	}
	if c.setBlockRecorded(x, y, z, nextState, &res) {
		c.propagateRedstoneAround(x, y, z, oldState, nextState, &res)
		return true, res
	}
	return false, res
}

// IsDispenserOrDropper reports whether state is `minecraft:dispenser` or `minecraft:dropper`.
func IsDispenserOrDropper(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return info.Name == "minecraft:dispenser" || info.Name == "minecraft:dropper"
}

// IsDispenserPowered reports whether a dispenser or dropper at (x, y, z)
// receives redstone power directly or via quasi-connectivity from (x, y+1, z),
// matching vanilla DispenserBlock.neighborChanged.
func (c *Cache) IsDispenserPowered(x, y, z int) bool {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false
	}
	if c.IsBlockPowered(x, y, z) {
		return true
	}
	if y+1 < MinY+WorldHeight && c.IsBlockPowered(x, y+1, z) {
		return true
	}
	return false
}

func (c *Cache) evaluateDispenserRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsDispenserPowered(x, y, z)
	wasTriggered := info.Properties["triggered"] == "true"
	if powered && !wasTriggered {
		if nextSt, ok := withStateProperty(state, "triggered", "true"); ok {
			c.setBlockRecorded(x, y, z, nextSt, res)
		}
		c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, DispenserTickDelay)
	} else if !powered && wasTriggered {
		if nextSt, ok := withStateProperty(state, "triggered", "false"); ok {
			c.setBlockRecorded(x, y, z, nextSt, res)
		}
	}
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

func (c *Cache) evaluateHopperRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsBlockPowered(x, y, z)
	wantEnabled := "true"
	if powered {
		wantEnabled = "false"
	}
	if info.Properties["enabled"] != wantEnabled {
		if nextSt, ok := withStateProperty(state, "enabled", wantEnabled); ok {
			c.setBlockRecorded(x, y, z, nextSt, res)
		}
	}
}

func (c *Cache) isRailAffectedBySeeds(pos BlockPos, seeds []BlockPos) bool {
	for _, s := range seeds {
		dist := absInt(pos.X-s.X) + absInt(pos.Y-s.Y) + absInt(pos.Z-s.Z)
		if dist <= 1 {
			return true
		}
		if dist == 2 {
			for _, off := range sixNeighborOffsets {
				mx, my, mz := pos.X+off[0], pos.Y+off[1], pos.Z+off[2]
				if absInt(mx-s.X)+absInt(my-s.Y)+absInt(mz-s.Z) == 1 {
					if my >= MinY && my < MinY+WorldHeight && isConductiveSolidBlock(c.GetBlock(mx, my, mz)) {
						return true
					}
				}
			}
		}
	}
	return false
}

func (c *Cache) evaluateRailRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsBlockPowered(x, y, z)
	wantPowered := "false"
	if powered {
		wantPowered = "true"
	}
	if info.Properties["powered"] != wantPowered {
		if nextSt, ok := withStateProperty(state, "powered", wantPowered); ok {
			if c.setBlockRecorded(x, y, z, nextSt, res) {
				c.notifyRailPowerChanged(x, y, z, info.Name, powered)
			}
		}
	}
}

// IsHopperEnabledAt reports whether a `minecraft:hopper` at (x, y, z) is
// enabled (not locked by redstone power).
func (c *Cache) IsHopperEnabledAt(x, y, z int) bool {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:hopper" {
		return false
	}
	if c.IsBlockPowered(x, y, z) {
		return false
	}
	return info.Properties["enabled"] != "false"
}

// IsCrafterPowered reports whether a `minecraft:crafter` at (x, y, z) receives
// redstone power from any neighbor (matching vanilla CrafterBlock.neighborChanged).
func (c *Cache) IsCrafterPowered(x, y, z int) bool {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return false
	}
	return c.IsBlockPowered(x, y, z)
}

func (c *Cache) evaluateCrafterRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	powered := c.IsCrafterPowered(x, y, z)
	wasTriggered := info.Properties["triggered"] == "true"
	if powered && !wasTriggered {
		if nextSt, ok := withStateProperty(state, "triggered", "true"); ok {
			c.setBlockRecorded(x, y, z, nextSt, res)
		}
		c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, CrafterTickDelay)
	} else if !powered && (wasTriggered || info.Properties["crafting"] == "true") {
		curSt := state
		if s1, ok := withStateProperty(curSt, "triggered", "false"); ok {
			curSt = s1
		}
		if s2, ok := withStateProperty(curSt, "crafting", "false"); ok {
			curSt = s2
		}
		c.setBlockRecorded(x, y, z, curSt, res)
	}
}

// --- Chunk Reload Active-Tick Recovery & Redstone Runtime NBT Persistence ---

// RecoverChunkActiveBlockTicks scans loaded non-empty sections of chunk (cx, cz)
// after chunk load/reload and ensures that any block in an active transient or
// timed state (powered buttons, observers, target blocks, lightning rods,
// tripwires, pressure plates, unpowered lit redstone lamps, mismatched repeaters,
// comparators, redstone torches, frosted ice, fire, unsupported falling blocks,
// and flowing fluids) has its corresponding scheduled tick queued if not already pending.
func (c *Cache) RecoverChunkActiveBlockTicks(cx, cz int32) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	if ch == nil {
		return 0
	}

	type candidateBlock struct {
		x, y, z int
		state   uint16
	}
	var candidates []candidateBlock
	baseX := int(cx) * 16
	baseZ := int(cz) * 16

	ch.mu.RLock()
	for secIdx, sec := range ch.sections {
		if sec == nil {
			continue
		}
		secBaseY := MinY + secIdx*16
		for ly := 0; ly < 16; ly++ {
			y := secBaseY + ly
			if y < MinY || y >= MinY+WorldHeight {
				continue
			}
			for lz := 0; lz < 16; lz++ {
				z := baseZ + lz
				for lx := 0; lx < 16; lx++ {
					x := baseX + lx
					st := ch.getBlock(x, y, z)
					if st == StateAir || st == StateStone || st == StateDirt || st == StateBedrock {
						continue
					}
					candidates = append(candidates, candidateBlock{
						x:     x,
						y:     y,
						z:     z,
						state: st,
					})
				}
			}
		}
	}
	ch.mu.RUnlock()

	recovered := 0
	for _, cb := range candidates {
		info, ok := stateByID(cb.state)
		if !ok {
			continue
		}
		name := info.Name
		props := info.Properties

		switch {
		case name == "minecraft:observer":
			if props["powered"] == "true" && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, ObserverTickDelay)
				recovered++
			}

		case strings.HasSuffix(name, "_button"):
			if props["powered"] == "true" && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, ButtonTickDelay(cb.state))
				recovered++
			}

		case strings.HasSuffix(name, "lightning_rod"):
			if props["powered"] == "true" && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, LightningRodTickDelay)
				recovered++
			}

		case name == "minecraft:target":
			if p, _ := strconv.Atoi(props["power"]); p > 0 && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, TargetBlockProjectileTickDelay)
				recovered++
			}

		case name == "minecraft:tripwire" || name == "minecraft:tripwire_hook":
			if props["powered"] == "true" && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, TripwireTickDelay)
				recovered++
			}

		case strings.HasSuffix(name, "_pressure_plate"):
			p, _ := strconv.Atoi(props["power"])
			if (props["powered"] == "true" || p > 0) && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, PressurePlateTickDelay)
				recovered++
			}

		case name == "minecraft:redstone_lamp":
			if props["lit"] == "true" && !c.IsBlockPowered(cb.x, cb.y, cb.z) &&
				!c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, RedstoneLampTurnOffDelay)
				recovered++
			}

		case name == "minecraft:repeater":
			if props["locked"] != "true" {
				isPowered := props["powered"] == "true"
				shouldTurnOn := c.repeaterInputSignal(cb.x, cb.y, cb.z, props["facing"]) > 0
				if isPowered != shouldTurnOn && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
					c.ScheduleBlockUpdateWithPriority(cb.x, cb.y, cb.z, UpdateRedstone, RepeaterDelayTicks(cb.state), c.RepeaterTickPriority(cb.x, cb.y, cb.z, cb.state))
					recovered++
				}
			}

		case name == "minecraft:comparator":
			isPowered := props["powered"] == "true"
			out := c.computeComparatorOutput(cb.x, cb.y, cb.z, info)
			if isPowered != (out > 0) && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdateWithPriority(cb.x, cb.y, cb.z, UpdateRedstone, ComparatorTickDelay, c.ComparatorTickPriority(cb.x, cb.y, cb.z, cb.state))
				recovered++
			}

		case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
			wantLit := !c.isTorchSupportPowered(cb.x, cb.y, cb.z, info)
			curLit := props["lit"] == "true"
			if wantLit != curLit && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, RedstoneTorchTickDelay)
				recovered++
			}

		case name == "minecraft:frosted_ice":
			if !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, 20)
				recovered++
			}

		case name == "minecraft:fire":
			if !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateFire) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateFire, FireTickDelay)
				recovered++
			}

		case name == "minecraft:repeating_command_block":
			if be, ok := c.CommandBlockEntityAt(cb.x, cb.y, cb.z); ok && (be.Auto || be.Powered) && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone) {
				c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateRedstone, CommandBlockTickDelay)
				recovered++
			}

		default:
			if IsFallingBlock(cb.state) && (cb.y == c.minY() || (cb.y > c.minY() && isFreeToFallThrough(c.GetBlock(cb.x, cb.y-1, cb.z)))) {
				if !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateFalling) {
					c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateFalling, FallingBlockDelayFor(cb.state))
					recovered++
				}
			} else if kind, lvl, isFluid := isStandaloneFluidBlock(cb.state); isFluid {
				needsTick := lvl > 0
				if !needsTick {
					if cb.y > MinY && c.GetBlock(cb.x, cb.y-1, cb.z) == 0 {
						needsTick = true
					} else {
						for _, d := range cardinalDirs {
							if c.GetBlock(cb.x+d.dx, cb.y, cb.z+d.dz) == 0 {
								needsTick = true
								break
							}
						}
					}
				}
				if needsTick && !c.HasPendingBlockUpdate(cb.x, cb.y, cb.z, UpdateFluid) {
					c.ScheduleBlockUpdate(cb.x, cb.y, cb.z, UpdateFluid, c.fluidTickDelayFor(kind))
					recovered++
				}
			}
		}
	}
	return recovered
}

// ExportRedstoneRuntimeNBT exports all pending scheduled block/fluid ticks,
// piston runtime entries, and observer retrigger entries on c into an NBT compound.
func (c *Cache) ExportRedstoneRuntimeNBT() *nbt.Compound {
	root := nbt.NewCompound()
	if c == nil {
		return root
	}
	allTicks := c.ExportScheduledBlockTicks()
	var blockEntries, fluidEntries []ScheduledBlockTickEntry
	for _, e := range allTicks {
		if e.Kind == UpdateFluid {
			fluidEntries = append(fluidEntries, e)
		} else {
			blockEntries = append(blockEntries, e)
		}
	}
	root.Set("block_ticks", EncodeScheduledBlockTicksNBT(blockEntries))
	root.Set("fluid_ticks", EncodeScheduledBlockTicksNBT(fluidEntries))
	root.Set("piston_runtime", EncodePistonRuntimeNBT(c.ExportPistonRuntimeEntries()))
	root.Set("observer_runtime", EncodeObserverRuntimeNBT(c.ExportObserverRuntimeEntries()))
	return root
}

// ImportRedstoneRuntimeNBT restores scheduled block/fluid ticks, piston runtime
// entries, and observer retrigger entries onto c from an NBT compound.
func (c *Cache) ImportRedstoneRuntimeNBT(root *nbt.Compound) int {
	if c == nil || root == nil {
		return 0
	}
	imported := 0
	if btTag, ok := root.Get("block_ticks"); ok {
		if list, ok := btTag.(nbt.List); ok {
			imported += c.ImportScheduledBlockTicks(DecodeScheduledBlockTicksNBT(list, false))
		}
	}
	if ftTag, ok := root.Get("fluid_ticks"); ok {
		if list, ok := ftTag.(nbt.List); ok {
			imported += c.ImportScheduledBlockTicks(DecodeScheduledBlockTicksNBT(list, true))
		}
	}
	if prTag, ok := root.Get("piston_runtime"); ok {
		if list, ok := prTag.(nbt.List); ok {
			imported += c.ImportPistonRuntimeEntries(DecodePistonRuntimeNBT(list))
		}
	}
	if orTag, ok := root.Get("observer_runtime"); ok {
		if list, ok := orTag.(nbt.List); ok {
			imported += c.ImportObserverRuntimeEntries(DecodeObserverRuntimeNBT(list))
		}
	}
	return imported
}

// UnloadChunkRedstoneRuntime extracts and removes all scheduled block/fluid
// ticks, piston runtime entries, and observer retrigger entries in chunk (cx, cz),
// returning them serialized as an NBT compound ready for chunk persistence.
func (c *Cache) UnloadChunkRedstoneRuntime(cx, cz int32) *nbt.Compound {
	root := nbt.NewCompound()
	if c == nil {
		return root
	}
	ticks := c.UnloadChunkScheduledBlockTicks(cx, cz)
	var blockEntries, fluidEntries []ScheduledBlockTickEntry
	for _, e := range ticks {
		if e.Kind == UpdateFluid {
			fluidEntries = append(fluidEntries, e)
		} else {
			blockEntries = append(blockEntries, e)
		}
	}
	root.Set("block_ticks", EncodeScheduledBlockTicksNBT(blockEntries))
	root.Set("fluid_ticks", EncodeScheduledBlockTicksNBT(fluidEntries))
	root.Set("piston_runtime", EncodePistonRuntimeNBT(c.UnloadChunkPistonRuntime(cx, cz)))
	root.Set("moving_pistons", EncodeMovingPistonsNBT(c.UnloadChunkMovingPistons(cx, cz)))
	root.Set("falling_blocks", EncodeFallingBlocksNBT(c.UnloadChunkFallingBlocks(cx, cz)))
	root.Set("observer_runtime", EncodeObserverRuntimeNBT(c.UnloadChunkObservers(cx, cz)))
	return root
}

// LoadChunkRedstoneRuntime restores scheduled block/fluid ticks, piston runtime
// entries, falling block entities, and observer retrigger entries for chunk (cx, cz)
// from comp, and runs RecoverChunkActiveBlockTicks(cx, cz) to recover any unqueued
// active transient block states in the chunk.
func (c *Cache) LoadChunkRedstoneRuntime(cx, cz int32, comp *nbt.Compound) int {
	if c == nil {
		return 0
	}
	restored := 0
	if comp != nil {
		restored += c.LoadChunkScheduledTicksFromNBT(cx, cz, comp)
		if prTag, ok := comp.Get("piston_runtime"); ok {
			if list, ok := prTag.(nbt.List); ok {
				restored += c.ImportPistonRuntimeEntries(DecodePistonRuntimeNBT(list))
			}
		}
		if mpTag, ok := comp.Get("moving_pistons"); ok {
			if list, ok := mpTag.(nbt.List); ok {
				restored += c.ImportMovingPistonsNBT(list)
			}
		}
		if fbTag, ok := comp.Get("falling_blocks"); ok {
			if list, ok := fbTag.(nbt.List); ok {
				restored += c.ImportChunkFallingBlocks(cx, cz, DecodeFallingBlocksNBT(list))
			}
		}
		if orTag, ok := comp.Get("observer_runtime"); ok {
			if list, ok := orTag.(nbt.List); ok {
				restored += c.ImportObserverRuntimeEntries(DecodeObserverRuntimeNBT(list))
			}
		}
	}
	restored += c.RecoverChunkActiveBlockTicks(cx, cz)
	return restored
}

type trappedChestOpenKey struct {
	c       *Cache
	x, y, z int
}

var trappedChestOpenCounts sync.Map // map[trappedChestOpenKey]int

// IsTrappedChestBlock reports whether state is a minecraft:trapped_chest.
func IsTrappedChestBlock(state uint16) bool {
	return BlockName(state) == "minecraft:trapped_chest"
}

// IsBarrelBlock reports whether state is a minecraft:barrel.
func IsBarrelBlock(state uint16) bool {
	return BlockName(state) == "minecraft:barrel"
}

// IsEnderChestBlock reports whether state is a minecraft:ender_chest.
func IsEnderChestBlock(state uint16) bool {
	return BlockName(state) == "minecraft:ender_chest"
}

// IsPairableChestBlock reports whether state is a chest block that can form a
// double chest (minecraft:chest, minecraft:trapped_chest, or a copper_chest).
func IsPairableChestBlock(state uint16) bool {
	switch BlockName(state) {
	case "minecraft:chest", "minecraft:trapped_chest":
		return true
	default:
		return IsCopperChestBlock(state)
	}
}

func sameChestFamily(a, b uint16) bool {
	nameA := BlockName(a)
	nameB := BlockName(b)
	if nameA == "" || nameB == "" {
		return false
	}
	if nameA == nameB {
		return (nameA == "minecraft:chest" || nameA == "minecraft:trapped_chest") || IsCopperChestBlock(a)
	}
	return IsCopperChestBlock(a) && IsCopperChestBlock(b)
}

// IsChestBlockedAbove reports whether a chest or ender_chest at (x, y, z) is
// blocked from opening by a redstone-conductive solid block at (x, y+1, z),
// matching vanilla ChestBlock.isBlockedChestByBlock.
func (c *Cache) IsChestBlockedAbove(x, y, z int) bool {
	if c == nil || y+1 < MinY || y+1 >= MinY+WorldHeight {
		return false
	}
	return isConductiveSolidBlock(c.GetBlock(x, y+1, z))
}

// DoubleChestConnectedOffset returns the (dx, dz) offset toward the partner half
// of a chest with the given facing and chestType ("left" or "right"), and
// whether this half is the first half (slots 0..26, which in vanilla
// ChestBlock.getBlockType is ChestType.RIGHT).
func DoubleChestConnectedOffset(facing, chestType string) (dx, dz int, thisFirst bool, ok bool) {
	if chestType != "left" && chestType != "right" {
		return 0, 0, false, false
	}
	thisFirst = chestType == "right"
	switch facing {
	case "north":
		if chestType == "left" {
			return 1, 0, thisFirst, true
		}
		return -1, 0, thisFirst, true
	case "south":
		if chestType == "left" {
			return -1, 0, thisFirst, true
		}
		return 1, 0, thisFirst, true
	case "west":
		if chestType == "left" {
			return 0, -1, thisFirst, true
		}
		return 0, 1, thisFirst, true
	case "east":
		if chestType == "left" {
			return 0, 1, thisFirst, true
		}
		return 0, -1, thisFirst, true
	default:
		return 0, 0, false, false
	}
}

// DoubleChestPartnerAt returns the partner chest coordinates (px, py, pz) if
// the chest at (x, y, z) is paired as a double chest ("left" or "right") with
// a matching partner half. thisFirst is true when (x, y, z) is the first 27
// slots (type="right" in vanilla ChestBlock.getBlockType).
func (c *Cache) DoubleChestPartnerAt(x, y, z int) (px, py, pz int, thisFirst bool, ok bool) {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return 0, 0, 0, false, false
	}
	state := c.GetBlock(x, y, z)
	if !IsPairableChestBlock(state) {
		return 0, 0, 0, false, false
	}
	info, ok := stateByID(state)
	if !ok {
		return 0, 0, 0, false, false
	}
	chestType := info.Properties["type"]
	facing := info.Properties["facing"]
	dx, dz, first, ok := DoubleChestConnectedOffset(facing, chestType)
	if !ok {
		return 0, 0, 0, false, false
	}
	px, py, pz = x+dx, y, z+dz
	pState := c.GetBlock(px, py, pz)
	if !sameChestFamily(state, pState) {
		return 0, 0, 0, false, false
	}
	pInfo, ok := stateByID(pState)
	if !ok || pInfo.Properties["facing"] != facing {
		return 0, 0, 0, false, false
	}
	wantPartnerType := "right"
	if chestType == "right" {
		wantPartnerType = "left"
	}
	if pInfo.Properties["type"] != wantPartnerType {
		return 0, 0, 0, false, false
	}
	return px, py, pz, first, true
}

// ResolveChestPlacementStateAt resolves the placed state for a chest,
// trapped_chest, or copper_chest at (x, y, z) given the player's horizontal
// look direction and sneaking flag, and returns the updated partner state if
// the placed chest pairs with an adjacent single chest of the same family.
func (c *Cache) ResolveChestPlacementStateAt(
	x, y, z int,
	baseState uint16,
	playerHorizLookDir string,
	sneaking bool,
) (placedState uint16, partnerPos BlockPos, partnerState uint16, hasPartner bool) {
	placedState = baseState
	if !IsPairableChestBlock(baseState) {
		return placedState, BlockPos{}, 0, false
	}
	chestFacing := oppositeDirection(playerHorizLookDir)
	if chestFacing == "" {
		chestFacing = "north"
	}
	if st, ok := WithBlockProperty(placedState, "facing", chestFacing); ok {
		placedState = st
	}
	if st, ok := WithBlockProperty(placedState, "type", "single"); ok {
		placedState = st
	}
	if c == nil || sneaking || y < MinY || y >= MinY+WorldHeight {
		return placedState, BlockPos{}, 0, false
	}
	for _, candidateType := range []string{"left", "right"} {
		dx, dz, _, ok := DoubleChestConnectedOffset(chestFacing, candidateType)
		if !ok {
			continue
		}
		nx, nz := x+dx, z+dz
		nState := c.GetBlock(nx, y, nz)
		if !sameChestFamily(placedState, nState) {
			continue
		}
		nInfo, ok := stateByID(nState)
		if !ok || nInfo.Properties["facing"] != chestFacing || nInfo.Properties["type"] != "single" {
			continue
		}
		partnerType := "right"
		if candidateType == "right" {
			partnerType = "left"
		}
		thisPaired, ok1 := WithBlockProperty(placedState, "type", candidateType)
		partnerPaired, ok2 := WithBlockProperty(nState, "type", partnerType)
		if ok1 && ok2 {
			return thisPaired, BlockPos{X: nx, Y: y, Z: nz}, partnerPaired, true
		}
	}
	return placedState, BlockPos{}, 0, false
}

// TrappedChestOpenCountAt returns the current viewer count for a trapped_chest
// at (x, y, z) (or 0 if none / not a trapped_chest).
func (c *Cache) TrappedChestOpenCountAt(x, y, z int) int {
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return 0
	}
	if !IsTrappedChestBlock(c.GetBlock(x, y, z)) {
		return 0
	}
	if v, ok := trappedChestOpenCounts.Load(trappedChestOpenKey{c: c, x: x, y: y, z: z}); ok {
		if n, ok := v.(int); ok && n > 0 {
			return n
		}
	}
	return 0
}

// SetTrappedChestOpenCount sets the active viewer count on a trapped_chest at
// (x, y, z) (and its paired double-chest partner, if any) and propagates
// redstone updates at (x, y, z) and (x, y-1, z), matching
// TrappedChestBlockEntity.signalOpenCount in vanilla 26.1.2.
func (c *Cache) SetTrappedChestOpenCount(x, y, z, count int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || y < MinY || y >= MinY+WorldHeight {
		return res
	}
	if count < 0 {
		count = 0
	}
	updateOne := func(tx, ty, tz int) {
		key := trappedChestOpenKey{c: c, x: tx, y: ty, z: tz}
		if count == 0 {
			trappedChestOpenCounts.Delete(key)
		} else {
			trappedChestOpenCounts.Store(key, count)
		}
		st := c.GetBlock(tx, ty, tz)
		c.propagateRedstoneAround(tx, ty, tz, st, st, &res)
		if ty-1 >= MinY {
			belowSt := c.GetBlock(tx, ty-1, tz)
			c.propagateRedstoneAround(tx, ty-1, tz, belowSt, belowSt, &res)
		}
	}
	px, py, pz, _, hasPartner := c.DoubleChestPartnerAt(x, y, z)
	updateOne(x, y, z)
	if hasPartner {
		updateOne(px, py, pz)
	}
	return res
}



