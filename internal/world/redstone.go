// Core redstone signal queries, wire connectivity, dust network propagation,
// conductivity rules, block-state helpers, and per-cache cleanup hooks.

package world

import (
	"slices"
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
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagRedstoneComponent != 0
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
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagConductiveSolid != 0
}

// RedstonePowerAt returns the redstone signal level (0..15) at (x, y, z).
// For redstone_wire it returns the wire's power property; for power sources it
// returns their active output level; for other blocks it returns the strongest
// signal received from adjacent blocks.
func (c *Cache) RedstonePowerAt(x, y, z int) int {
	ensureBlockUpdateTables()
	if !c.inYBounds(y) {
		return 0
	}
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates {
		return 0
	}
	meta := buStateTable[state]
	if meta.flags&buFlagRedstoneWire != 0 {
		return int(meta.rsPower)
	}
	if meta.flags&buFlagComparator != 0 {
		return c.ComparatorOutputSignalAt(x, y, z)
	}
	if meta.flags&buFlagRedstoneComponent != 0 {
		info := stateByIDTable[state]
		switch info.Name {
		case "minecraft:redstone_block":
			return MaxRedstonePower
		case "minecraft:lever", "minecraft:detector_rail", "minecraft:observer",
			"minecraft:lightning_rod", "minecraft:tripwire_hook", "minecraft:repeater", "minecraft:lectern":
			if meta.rsSourceKind != rsSourceNone {
				return MaxRedstonePower
			}
			return 0
		case "minecraft:redstone_torch", "minecraft:redstone_wall_torch":
			if meta.flags&buFlagPoweredOrLit != 0 {
				return MaxRedstonePower
			}
			return 0
		case "minecraft:jukebox":
			return c.jukeboxRedstoneSignalAt(x, y, z, info.Properties)
		case "minecraft:target":
			p := int(meta.rsPower)
			if nb := c.BestNeighborSignal(x, y, z); nb > p {
				return nb
			}
			return p
		case "minecraft:light_weighted_pressure_plate", "minecraft:heavy_weighted_pressure_plate",
			"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor", "minecraft:daylight_detector":
			return int(meta.rsPower)
		}
		if meta.flags&(buFlagButton|buFlagPressurePlate|buFlagLightningRod) != 0 {
			if meta.flags&buFlagPoweredOrLit != 0 {
				return MaxRedstonePower
			}
			return 0
		}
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
	ensureBlockUpdateTables()
	if !c.inYBounds(sy) {
		return 0
	}
	r := c.newLocalBlockReader()
	sig := c.signalFromNeighborExcludingR(&r, sx, sy, sz, tx, ty, tz, BlockPos{X: tx, Y: ty, Z: tz}, true)
	r.release()
	return sig
}

func (c *Cache) bestNeighborSignalExcluding(x, y, z int, excludePos BlockPos, hasExclude bool) int {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	sig := c.bestNeighborSignalExcludingR(&r, x, y, z, excludePos, hasExclude)
	r.release()
	return sig
}

func (c *Cache) bestNeighborSignalExcludingR(r *localBlockReader, x, y, z int, excludePos BlockPos, hasExclude bool) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		if hasExclude && nx == excludePos.X && ny == excludePos.Y && nz == excludePos.Z {
			continue
		}
		sig := c.signalFromNeighborExcludingR(r, nx, ny, nz, x, y, z, excludePos, hasExclude)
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
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	sig := c.signalFromNeighborExcludingR(&r, sx, sy, sz, tx, ty, tz, excludePos, hasExclude)
	r.release()
	return sig
}

func (c *Cache) signalFromNeighborExcludingR(r *localBlockReader, sx, sy, sz, tx, ty, tz int, excludePos BlockPos, hasExclude bool) int {
	sState := r.get(sx, sy, sz)
	sig := c.emittedSignalFromStateR(r, sState, sx, sy, sz, tx, ty, tz, false, false)
	if int(sState) < totalBlockStates && buStateTable[sState].flags&buFlagConductiveSolid != 0 {
		if sp := c.strongPowerToSolidBlockR(r, sx, sy, sz, excludePos, hasExclude, false); sp > sig {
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
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	sig := c.strongPowerToSolidBlockR(&r, bx, by, bz, excludePos, hasExclude, ignoreWire)
	r.release()
	return sig
}

func (c *Cache) strongPowerToSolidBlockR(r *localBlockReader, bx, by, bz int, excludePos BlockPos, hasExclude, ignoreWire bool) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := bx+off[0], by+off[1], bz+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		if hasExclude && nx == excludePos.X && ny == excludePos.Y && nz == excludePos.Z {
			continue
		}
		nState := r.get(nx, ny, nz)
		sig := c.emittedSignalFromStateR(r, nState, nx, ny, nz, bx, by, bz, true, ignoreWire)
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
	ensureBlockUpdateTables()
	if !c.inYBounds(sy) {
		return 0
	}
	r := c.newLocalBlockReader()
	state := r.get(sx, sy, sz)
	sig := c.emittedSignalFromStateR(&r, state, sx, sy, sz, tx, ty, tz, directOnly, ignoreWire)
	r.release()
	return sig
}

func (c *Cache) emittedSignalFromStateR(r *localBlockReader, state uint16, sx, sy, sz, tx, ty, tz int, directOnly, ignoreWire bool) int {
	if int(state) >= totalBlockStates {
		return 0
	}
	meta := buStateTable[state]
	switch meta.rsSourceKind {
	case rsSourceNone:
		return 0

	case rsSourceWeakOnly:
		if directOnly {
			return 0
		}
		return int(meta.rsPower)

	case rsSourceDirOnly:
		if meta.rsDir < 6 {
			off := buDirOffsets[meta.rsDir]
			if tx == sx+off[0] && ty == sy+off[1] && tz == sz+off[2] {
				return int(meta.rsPower)
			}
		}
		return 0

	case rsSourceAttached:
		if !directOnly {
			return int(meta.rsPower)
		}
		if meta.rsDir < 6 {
			off := buDirOffsets[meta.rsDir]
			if tx == sx+off[0] && ty == sy+off[1] && tz == sz+off[2] {
				return int(meta.rsPower)
			}
		}
		return 0

	case rsSourceTorch:
		if meta.rsDir < 6 {
			off := buDirOffsets[meta.rsDir]
			if tx == sx+off[0] && ty == sy+off[1] && tz == sz+off[2] {
				return 0
			}
		}
		if directOnly {
			if tx == sx && ty == sy+1 && tz == sz {
				return int(meta.rsPower)
			}
			return 0
		}
		return int(meta.rsPower)

	case rsSourceWire:
		if ignoreWire {
			return 0
		}
		// Wire powers the block directly beneath it.
		if tx == sx && ty == sy-1 && tz == sz {
			return int(meta.rsPower)
		}
		// Wire never powers the block above it.
		if ty != sy {
			return 0
		}
		dx := tx - sx
		dz := tz - sz
		var bit uint8
		switch {
		case dx == 0 && dz == -1: // north
			bit = 1 << 4
		case dx == 0 && dz == 1: // south
			bit = 1 << 5
		case dx == -1 && dz == 0: // west
			bit = 1 << 6
		case dx == 1 && dz == 0: // east
			bit = 1 << 7
		default:
			return 0
		}
		if meta.wireMasks&bit != 0 {
			return int(meta.rsPower)
		}
		return 0

	case rsSourceCalibSculk:
		if meta.rsDir < 6 {
			off := buDirOffsets[meta.rsDir]
			if tx == sx+off[0] && ty == sy+off[1] && tz == sz+off[2] {
				return 0
			}
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return int(meta.rsPower)
		}
		return 0

	case rsSourceComparator:
		if meta.rsDir < 6 {
			off := buDirOffsets[meta.rsDir]
			if tx == sx+off[0] && ty == sy+off[1] && tz == sz+off[2] {
				r.release()
				return c.ComparatorOutputSignalAt(sx, sy, sz)
			}
		}
		return 0

	case rsSourceJukebox:
		if directOnly {
			return 0
		}
		r.release()
		return c.jukeboxRedstoneSignalAt(sx, sy, sz, stateByIDTable[state].Properties)

	case rsSourceTrappedChest:
		r.release()
		sig := clampPower(c.TrappedChestOpenCountAt(sx, sy, sz))
		if sig <= 0 {
			return 0
		}
		if !directOnly || (tx == sx && ty == sy-1 && tz == sz) {
			return sig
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

type redstoneScratch struct {
	toggledTorches       posSet
	evaluatedComparators posIntMap
	lastComparatorOutput posIntMap
	seeds                []BlockPos
	seedSeen             posSet
	allSeeds             []BlockPos
	allSeedSeen          posSet
	nextSeeds            []BlockPos
	candidates           []BlockPos
	candSeen             posSet
	wireSet              posSet
	wireQueue            []BlockPos
	wirePower            posIntMap
	wireBuckets          [MaxRedstonePower + 1][]BlockPos
	wireChanged          []BlockPos
}

var redstoneScratchPool = sync.Pool{
	New: func() any {
		sc := &redstoneScratch{
			seeds:       make([]BlockPos, 0, 16),
			allSeeds:    make([]BlockPos, 0, 32),
			nextSeeds:   make([]BlockPos, 0, 16),
			candidates:  make([]BlockPos, 0, 32),
			wireQueue:   make([]BlockPos, 0, 32),
			wireChanged: make([]BlockPos, 0, 32),
		}
		sc.toggledTorches.initCap(64)
		sc.evaluatedComparators.initCap(64)
		sc.lastComparatorOutput.initCap(64)
		sc.seedSeen.initCap(64)
		sc.allSeedSeen.initCap(64)
		sc.candSeen.initCap(256)
		sc.wireSet.initCap(64)
		sc.wirePower.initCap(64)
		return sc
	},
}

func getRedstoneScratch() *redstoneScratch {
	sc := redstoneScratchPool.Get().(*redstoneScratch)
	sc.toggledTorches.reset()
	sc.evaluatedComparators.reset()
	sc.lastComparatorOutput.reset()
	sc.seeds = sc.seeds[:0]
	sc.seedSeen.reset()
	sc.allSeeds = sc.allSeeds[:0]
	sc.allSeedSeen.reset()
	sc.nextSeeds = sc.nextSeeds[:0]
	sc.candidates = sc.candidates[:0]
	sc.candSeen.reset()
	sc.wireSet.reset()
	sc.wireQueue = sc.wireQueue[:0]
	sc.wirePower.reset()
	for i := range sc.wireBuckets {
		sc.wireBuckets[i] = sc.wireBuckets[i][:0]
	}
	sc.wireChanged = sc.wireChanged[:0]
	return sc
}

func putRedstoneScratch(sc *redstoneScratch) {
	if cap(sc.candidates) <= 4096 && cap(sc.wireQueue) <= 4096 && len(sc.candSeen.keys) <= 8192 {
		redstoneScratchPool.Put(sc)
	}
}

// propagateRedstoneAround recalculates redstone dust connection shapes and
// power levels (0..15 with decay), evaluates redstone torch inversions and
// comparators, schedules repeater delays, and updates doors, trapdoors, lamps,
// note blocks, dispensers, droppers, crafters, and pistons affected by a change at (x, y, z).
func (c *Cache) propagateRedstoneAround(x, y, z int, oldState, newState uint16, res *BlockUpdateResult) {
	ensureBlockUpdateTables()
	if !c.allowChainedNeighborUpdate() {
		return
	}
	sc := getRedstoneScratch()
	defer putRedstoneScratch(sc)

	addSeed := func(p BlockPos) {
		if sc.seedSeen.add(p) {
			sc.seeds = append(sc.seeds, p)
		}
	}
	addSeed(BlockPos{X: x, Y: y, Z: z})
	if sup, ok := redstoneSupportOf(x, y, z, oldState); ok {
		addSeed(sup)
	}
	if sup, ok := redstoneSupportOf(x, y, z, newState); ok {
		addSeed(sup)
	}
	if res != nil {
		for _, ch := range res.Changes {
			addSeed(ch.Pos)
			if sup, ok := redstoneSupportOf(ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.OldState); ok {
				addSeed(sup)
			}
		}
	}

	minY, maxY := c.yBounds()

	for pass := 0; pass < 8 && len(sc.seeds) > 0; pass++ {
		wireChanged := c.recalculateWireNetworksAroundScratch(sc, sc.seeds, res)

		sc.allSeeds = sc.allSeeds[:0]
		sc.allSeedSeen.reset()
		for _, p := range sc.seeds {
			if sc.allSeedSeen.add(p) {
				sc.allSeeds = append(sc.allSeeds, p)
			}
		}
		for _, wp := range wireChanged {
			if sc.allSeedSeen.add(wp) {
				sc.allSeeds = append(sc.allSeeds, wp)
			}
			if wp.Y > minY {
				below := BlockPos{X: wp.X, Y: wp.Y - 1, Z: wp.Z}
				if sc.allSeedSeen.add(below) {
					sc.allSeeds = append(sc.allSeeds, below)
				}
			}
		}

		c.collectMechanismCandidatesScratch(sc, sc.allSeeds)
		sc.nextSeeds = sc.nextSeeds[:0]

		for _, pos := range sc.candidates {
			if pos.Y < minY || pos.Y >= maxY {
				continue
			}
			st := c.GetBlock(pos.X, pos.Y, pos.Z)
			if int(st) >= totalBlockStates {
				continue
			}
			meta := buStateTable[st]
			if meta.mechKind == mechNone {
				continue
			}
			switch meta.mechKind {
			case mechRedstoneTorch:
				wantLit := !c.isTorchSupportPoweredFast(pos.X, pos.Y, pos.Z, meta)
				curLit := meta.flags&buFlagPoweredOrLit != 0
				if wantLit != curLit {
					if wantLit && c.IsRedstoneTorchBurnedOutAt(pos.X, pos.Y, pos.Z) {
						if !c.HasPendingBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone) {
							c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay)
						}
						continue
					}
					if sc.toggledTorches.has(pos) {
						// Prevent infinite combinational oscillation; schedule delayed flip.
						c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchTickDelay)
						continue
					}
					sc.toggledTorches.add(pos)
					if nextSt := meta.toggleState; nextSt != 0 {
						if c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res) {
							if !wantLit {
								if _, burnedOut := c.RecordRedstoneTorchToggleAt(pos.X, pos.Y, pos.Z); burnedOut {
									c.RescheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay, TickPriorityNormal)
								}
							}
							sc.nextSeeds = append(sc.nextSeeds, pos)
							sc.nextSeeds = append(sc.nextSeeds, BlockPos{X: pos.X, Y: pos.Y + 1, Z: pos.Z})
						}
					}
				}

			case mechRepeater:
				c.evaluateRepeaterOnNeighborFast(pos.X, pos.Y, pos.Z, st, meta, res)

			case mechComparator:
				out := c.computeComparatorOutputFast(pos.X, pos.Y, pos.Z, meta)
				wantPowered := out > 0
				curPowered := meta.flags&buFlagPoweredOrLit != 0
				prevOut, seenOut := sc.lastComparatorOutput.get(pos)
				outputChanged := !seenOut || prevOut != out
				evalCount, _ := sc.evaluatedComparators.get(pos)
				stateChanged := false
				if curPowered != wantPowered {
					if evalCount >= 2 {
						c.ScheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, ComparatorTickDelay, c.ComparatorTickPriority(pos.X, pos.Y, pos.Z, st))
						continue
					}
					if nextSt := meta.toggleState; nextSt != 0 {
						if c.setBlockRecorded(pos.X, pos.Y, pos.Z, nextSt, res) {
							stateChanged = true
						}
					}
				} else if seenOut && prevOut != out && evalCount >= 2 {
					c.ScheduleBlockUpdateWithPriority(pos.X, pos.Y, pos.Z, UpdateRedstone, ComparatorTickDelay, c.ComparatorTickPriority(pos.X, pos.Y, pos.Z, st))
					continue
				}
				sc.lastComparatorOutput.set(pos, out)
				if stateChanged || outputChanged || evalCount == 0 {
					sc.evaluatedComparators.set(pos, evalCount+1)
					sc.nextSeeds = append(sc.nextSeeds, pos)
					if meta.rsDir < 6 {
						off := buDirOffsets[meta.rsDir]
						sc.nextSeeds = append(sc.nextSeeds, BlockPos{X: pos.X + off[0], Y: pos.Y, Z: pos.Z + off[2]})
					}
				}

			case mechDoor:
				c.evaluateDoorRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechTrapdoor:
				c.evaluateTrapdoorRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechFenceGate:
				c.evaluateFenceGateRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechRedstoneLamp:
				if c.IsBlockPowered(pos.X, pos.Y, pos.Z) {
					if meta.flags&buFlagPoweredOrLit == 0 && meta.toggleState != 0 {
						c.setBlockRecorded(pos.X, pos.Y, pos.Z, meta.toggleState, res)
					}
				} else if meta.flags&buFlagPoweredOrLit != 0 {
					// Vanilla RedstoneLampBlock: turns ON immediately, but turns OFF after 4 game ticks (2 redstone ticks).
					c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, RedstoneLampTurnOffDelay)
				}

			case mechNoteBlock:
				c.evaluateNoteBlockRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechDispenser:
				c.evaluateDispenserRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechCrafter:
				c.evaluateCrafterRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechCommandBlock:
				c.evaluateCommandBlockRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechStructureBlock:
				c.evaluateStructureBlockRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechHopper:
				c.evaluateHopperRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)

			case mechRail:
				if c.isRailAffectedBySeeds(pos, sc.allSeeds) {
					c.evaluateRailRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)
				}

			case mechPiston:
				pistonChanged := c.evaluatePistonRedstone(pos.X, pos.Y, pos.Z, st, stateByIDTable[st], res)
				sc.nextSeeds = append(sc.nextSeeds, pistonChanged...)

			case mechSkull:
				wantPowered := c.IsBlockPowered(pos.X, pos.Y, pos.Z)
				curPowered := meta.flags&buFlagPoweredOrLit != 0
				if curPowered != wantPowered && meta.toggleState != 0 {
					c.setBlockRecorded(pos.X, pos.Y, pos.Z, meta.toggleState, res)
				}
			}
		}

		// Deduplicate nextSeeds into sc.seeds for the next pass.
		sc.seeds = sc.seeds[:0]
		if len(sc.nextSeeds) > 0 {
			sc.seedSeen.reset()
			for _, np := range sc.nextSeeds {
				if sc.seedSeen.add(np) {
					sc.seeds = append(sc.seeds, np)
				}
			}
		}
	}
}

func redstoneSupportOf(x, y, z int, state uint16) (BlockPos, bool) {
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates {
		return BlockPos{}, false
	}
	meta := buStateTable[state]
	if meta.flags&buFlagHasRedstoneSupport == 0 {
		return BlockPos{}, false
	}
	if meta.flags&buFlagRedstoneWallTorch != 0 {
		return BlockPos{X: x, Y: y + 1, Z: z}, true
	}
	if meta.supportDir < 6 {
		off := buDirOffsets[meta.supportDir]
		return BlockPos{X: x + off[0], Y: y + off[1], Z: z + off[2]}, true
	}
	return BlockPos{}, false
}

// recalculateWireNetworksAroundScratch discovers all connected redstone_wire blocks
// near seeds, recomputes their connection shapes (north/south/east/west) and
// power levels (0..15 with 1-per-block decay), updates changed wires in the
// chunk cache, and returns the positions of wires whose state changed.
func (c *Cache) recalculateWireNetworksAroundScratch(sc *redstoneScratch, seeds []BlockPos, res *BlockUpdateResult) []BlockPos {
	sc.wireSet.reset()
	sc.wireQueue = sc.wireQueue[:0]
	sc.wireChanged = sc.wireChanged[:0]

	r := c.newLocalBlockReader()
	for _, s := range seeds {
		for dx := -1; dx <= 1; dx++ {
			adx := dx
			if adx < 0 {
				adx = -adx
			}
			remX := 2 - adx
			nx := s.X + dx
			for dz := -1; dz <= 1; dz++ {
				adz := dz
				if adz < 0 {
					adz = -adz
				}
				remZ := remX - adz
				if remZ < 0 {
					continue
				}
				dyLim := 1
				if remZ < dyLim {
					dyLim = remZ
				}
				nz := s.Z + dz
				for dy := -dyLim; dy <= dyLim; dy++ {
					ny := s.Y + dy
					if ny < r.minY || ny >= r.maxY {
						continue
					}
					st := r.get(nx, ny, nz)
					if int(st) < totalBlockStates && buStateTable[st].flags&buFlagRedstoneWire != 0 {
						p := BlockPos{X: nx, Y: ny, Z: nz}
						if sc.wireSet.add(p) {
							sc.wireQueue = append(sc.wireQueue, p)
						}
					}
				}
			}
		}
	}

	if len(sc.wireQueue) == 0 {
		r.release()
		return nil
	}

	// BFS to collect the entire connected redstone_wire component(s).
	var nbBuf [8]BlockPos
	for head := 0; head < len(sc.wireQueue); head++ {
		cur := sc.wireQueue[head]
		n := c.connectedWireNeighborsR(&r, cur.X, cur.Y, cur.Z, &nbBuf)
		for i := 0; i < n; i++ {
			nb := nbBuf[i]
			if sc.wireSet.add(nb) {
				sc.wireQueue = append(sc.wireQueue, nb)
			}
		}
	}

	// 1. Compute external (non-wire) power for every wire in wireSet.
	sc.wirePower.reset()
	for i := range sc.wireBuckets {
		sc.wireBuckets[i] = sc.wireBuckets[i][:0]
	}
	for _, wp := range sc.wireQueue {
		ext := c.externalPowerForWireR(&r, wp.X, wp.Y, wp.Z)
		sc.wirePower.set(wp, ext)
		if ext > 0 {
			sc.wireBuckets[ext] = append(sc.wireBuckets[ext], wp)
		}
	}

	// 2. Propagate wire-to-wire power with -1 decay per step from 15 down to 2.
	for lvl := MaxRedstonePower; lvl >= 2; lvl-- {
		for i := 0; i < len(sc.wireBuckets[lvl]); i++ {
			u := sc.wireBuckets[lvl][i]
			if curPwr, _ := sc.wirePower.get(u); curPwr != lvl {
				continue
			}
			nextLvl := lvl - 1
			n := c.connectedWireNeighborsR(&r, u.X, u.Y, u.Z, &nbBuf)
			for j := 0; j < n; j++ {
				v := nbBuf[j]
				if !sc.wireSet.has(v) {
					continue
				}
				if vPwr, _ := sc.wirePower.get(v); nextLvl > vPwr {
					sc.wirePower.set(v, nextLvl)
					sc.wireBuckets[nextLvl] = append(sc.wireBuckets[nextLvl], v)
				}
			}
		}
	}

	// 3. Apply updated power and connection shapes (north/south/east/west) to each wire.
	grewChanges := false
	for i, wp := range sc.wireQueue {
		curState := r.get(wp.X, wp.Y, wp.Z)
		n, s, e, w := c.computeWireConnectionsR(&r, wp.X, wp.Y, wp.Z)
		pwr, _ := sc.wirePower.get(wp)
		newState := wireStateTable[n][s][e][w][pwr]
		if newState == 0 {
			continue
		}
		if curState != newState {
			r.release()
			if !grewChanges && res != nil {
				res.Changes = slices.Grow(res.Changes, len(sc.wireQueue)-i)
				grewChanges = true
			}
			if c.setBlockRecorded(wp.X, wp.Y, wp.Z, newState, res) {
				sc.wireChanged = append(sc.wireChanged, wp)
			}
		}
	}
	r.release()
	return sc.wireChanged
}

// connectedWireNeighborsR populates out with adjacent redstone_wire positions
// that share a conductive edge with the wire at (x, y, z) and returns the count.
func (c *Cache) connectedWireNeighborsR(r *localBlockReader, x, y, z int, out *[8]BlockPos) int {
	n := 0
	aboveBlocked := false
	if y+1 < r.maxY {
		aboveSt := r.get(x, y+1, z)
		aboveBlocked = int(aboveSt) < totalBlockStates && buStateTable[aboveSt].flags&buFlagConductiveSolid != 0
	}

	for _, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := r.get(nx, y, nz)
		var hf uint64
		if int(horizState) < totalBlockStates {
			hf = buStateTable[horizState].flags
		}
		if hf&buFlagRedstoneWire != 0 {
			out[n] = BlockPos{X: nx, Y: y, Z: nz}
			n++
		}
		// Step up to (nx, y+1, nz) if not blocked above (x, y, z).
		if !aboveBlocked && y+1 < r.maxY {
			upSt := r.get(nx, y+1, nz)
			if int(upSt) < totalBlockStates && buStateTable[upSt].flags&buFlagRedstoneWire != 0 {
				out[n] = BlockPos{X: nx, Y: y + 1, Z: nz}
				n++
			}
		}
		// Step down to (nx, y-1, nz) if (nx, y, nz) is not a solid conductive block.
		if y > r.minY && hf&buFlagConductiveSolid == 0 {
			downSt := r.get(nx, y-1, nz)
			if int(downSt) < totalBlockStates && buStateTable[downSt].flags&buFlagRedstoneWire != 0 {
				out[n] = BlockPos{X: nx, Y: y - 1, Z: nz}
				n++
			}
		}
	}
	return n
}

// externalPowerForWireR returns the strongest non-wire redstone signal (0..15)
// powering the redstone_wire at (x, y, z).
func (c *Cache) externalPowerForWireR(r *localBlockReader, x, y, z int) int {
	best := 0
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		nState := r.get(nx, ny, nz)
		if int(nState) >= totalBlockStates {
			continue
		}
		nf := buStateTable[nState].flags
		if nf&buFlagRedstoneWire != 0 {
			continue
		}
		sig := c.emittedSignalFromStateR(r, nState, nx, ny, nz, x, y, z, false, true)
		if nf&buFlagConductiveSolid != 0 {
			if sp := c.strongPowerToSolidBlockR(r, nx, ny, nz, BlockPos{X: x, Y: y, Z: z}, true, true); sp > sig {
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

// computeWireConnectionsR computes the north, south, east, west connection
// indices (wireConnNone/wireConnSide/wireConnUp) for a redstone_wire at (x, y, z).
func (c *Cache) computeWireConnectionsR(r *localBlockReader, x, y, z int) (north, south, east, west uint8) {
	aboveBlocked := false
	if y+1 < r.maxY {
		aboveSt := r.get(x, y+1, z)
		aboveBlocked = int(aboveSt) < totalBlockStates && buStateTable[aboveSt].flags&buFlagConductiveSolid != 0
	}
	var conns [4]uint8

	for i, d := range cardinalDirs {
		nx, nz := x+d.dx, z+d.dz
		horizState := r.get(nx, y, nz)
		var hm buStateMeta
		if int(horizState) < totalBlockStates {
			hm = buStateTable[horizState]
		}

		if !aboveBlocked && y+1 < r.maxY {
			upSt := r.get(nx, y+1, nz)
			if int(upSt) < totalBlockStates && buStateTable[upSt].flags&buFlagRedstoneWire != 0 {
				if hm.flags&buFlagSturdySupport != 0 {
					conns[i] = wireConnUp
				} else {
					conns[i] = wireConnSide
				}
				continue
			}
		}
		if hm.wireMasks&(1<<uint(i)) != 0 {
			conns[i] = wireConnSide
			continue
		}
		if hm.flags&buFlagConductiveSolid == 0 && y > r.minY {
			downSt := r.get(nx, y-1, nz)
			if int(downSt) < totalBlockStates && buStateTable[downSt].flags&buFlagRedstoneWire != 0 {
				conns[i] = wireConnSide
			}
		}
	}

	// Vanilla straight-line rule: if a wire connects on only 1 side, extend
	// the opposite side to "side" so it forms a line along that axis.
	north, south, west, east = conns[0], conns[1], conns[2], conns[3]
	nConnected := north != wireConnNone
	sConnected := south != wireConnNone
	wConnected := west != wireConnNone
	eConnected := east != wireConnNone

	if !wConnected && !eConnected {
		if nConnected && !sConnected {
			south = wireConnSide
		} else if sConnected && !nConnected {
			north = wireConnSide
		}
	}
	if !nConnected && !sConnected {
		if wConnected && !eConnected {
			east = wireConnSide
		} else if eConnected && !wConnected {
			west = wireConnSide
		}
	}
	return north, south, east, west
}

func (c *Cache) collectMechanismCandidatesScratch(sc *redstoneScratch, seeds []BlockPos) {
	sc.candSeen.reset()
	sc.candidates = sc.candidates[:0]

	r := c.newLocalBlockReader()
	for _, s := range seeds {
		for dx := -2; dx <= 2; dx++ {
			adx := dx
			if adx < 0 {
				adx = -adx
			}
			remX := 2 - adx
			nx := s.X + dx
			for dz := -remX; dz <= remX; dz++ {
				adz := dz
				if adz < 0 {
					adz = -adz
				}
				remZ := remX - adz
				nz := s.Z + dz
				for dy := -remZ; dy <= remZ; dy++ {
					ny := s.Y + dy
					if ny < r.minY || ny >= r.maxY {
						continue
					}
					st := r.get(nx, ny, nz)
					if int(st) >= totalBlockStates || buStateTable[st].mechKind == mechNone {
						continue
					}
					p := BlockPos{X: nx, Y: ny, Z: nz}
					if sc.candSeen.add(p) {
						sc.candidates = append(sc.candidates, p)
					}
				}
			}
		}
	}
	r.release()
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
