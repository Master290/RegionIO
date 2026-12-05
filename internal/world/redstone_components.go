// Redstone logic and sensor components: torches, repeaters, comparators,
// jukeboxes, sculk sensors, target blocks, lightning rods, and daylight detectors.

package world

import (
	"math"
	"strconv"
	"strings"
	"sync"
)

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
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates || buStateTable[state].flags&buFlagRepeater == 0 {
		return 1
	}
	return int(buStateTable[state].extraByte)
}

// CycleRepeaterDelay cycles the delay property of a minecraft:repeater at
// (x, y, z) from 1 -> 2 -> 3 -> 4 -> 1.
func (c *Cache) CycleRepeaterDelay(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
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
	if !c.inYBounds(y) {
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
	if !c.inYBounds(y) {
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
	if !c.inYBounds(y) {
		return res
	}
	st := c.GetBlock(x, y, z)
	c.propagateRedstoneAround(x, y, z, st, st, &res)
	return res
}

// ComparatorOutputSignalAt returns the active analog redstone signal (0..15)
// emitted by a minecraft:comparator at (x, y, z).
func (c *Cache) ComparatorOutputSignalAt(x, y, z int) int {
	ensureBlockUpdateTables()
	if !c.inYBounds(y) {
		return 0
	}
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates || buStateTable[state].flags&buFlagComparator == 0 {
		return 0
	}
	out := c.computeComparatorOutputFast(x, y, z, buStateTable[state])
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

func (c *Cache) computeComparatorOutputFast(x, y, z int, meta buStateMeta) int {
	outDX, outDZ := 0, 1
	if meta.rsDir < 6 {
		off := buDirOffsets[meta.rsDir]
		outDX, outDZ = off[0], off[2]
	}
	inDX, inDZ := -outDX, -outDZ
	rear := c.comparatorRearSignalOffset(x, y, z, inDX, inDZ)
	if rear <= 0 {
		return 0
	}
	side := c.comparatorSideSignalOffset(x, y, z, outDX, outDZ)
	if meta.flags&buFlagLockedOrSubtract != 0 {
		return clampPower(rear - side)
	}
	if rear >= side {
		return clampPower(rear)
	}
	return 0
}

func hasAnalogOutputSignal(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagHasAnalogOutput != 0
}

func (c *Cache) comparatorRearSignal(x, y, z int, facing string) int {
	inDX, inDZ := RepeaterInputOffset(facing)
	return c.comparatorRearSignalOffset(x, y, z, inDX, inDZ)
}

func (c *Cache) comparatorRearSignalOffset(x, y, z, inDX, inDZ int) int {
	ensureBlockUpdateTables()
	ix, iy, iz := x+inDX, y, z+inDZ
	if !c.inYBounds(iy) {
		return 0
	}
	inState := c.GetBlock(ix, iy, iz)
	if hasAnalogOutputSignal(inState) {
		return clampPower(c.analogSignalAt(ix, iy, iz))
	}
	sig := c.repeaterInputSignalOffset(x, y, z, inDX, inDZ)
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
	outDX, outDZ := RepeaterOutputOffset(facing)
	return c.comparatorSideSignalOffset(x, y, z, outDX, outDZ)
}

func (c *Cache) comparatorSideSignalOffset(x, y, z, outDX, outDZ int) int {
	ensureBlockUpdateTables()
	var sides [2][2]int
	if outDX != 0 {
		sides = [2][2]int{{0, -1}, {0, 1}}
	} else {
		sides = [2][2]int{{-1, 0}, {1, 0}}
	}
	best := 0
	r := c.newLocalBlockReader()
	for _, sd := range sides {
		sx, sz := x+sd[0], z+sd[1]
		sState := r.get(sx, y, sz)
		if int(sState) >= totalBlockStates {
			continue
		}
		sm := buStateTable[sState]
		var sig int
		switch {
		case sm.flags&buFlagRedstoneWire != 0:
			sig = int(sm.rsPower)
		case sm.rsSourceKind == rsSourceWeakOnly && sm.rsPower == MaxRedstonePower && stateByIDTable[sState].Name == "minecraft:redstone_block":
			sig = MaxRedstonePower
		case sm.flags&buFlagRepeater != 0:
			if sm.flags&buFlagPoweredOrLit != 0 && sm.rsDir < 6 {
				off := buDirOffsets[sm.rsDir]
				if sx+off[0] == x && sz+off[2] == z {
					sig = MaxRedstonePower
				}
			}
		case sm.flags&buFlagComparator != 0:
			if sm.rsDir < 6 {
				off := buDirOffsets[sm.rsDir]
				if sx+off[0] == x && sz+off[2] == z {
					r.release()
					sig = c.ComparatorOutputSignalAt(sx, y, sz)
				}
			}
		}
		if sig > best {
			best = sig
		}
	}
	r.release()
	return best
}

func (c *Cache) analogSignalAt(x, y, z int) int {
	if !c.inYBounds(y) {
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
	return c.isTorchSupportPoweredAtPos(x, y, z, sup)
}

func (c *Cache) isTorchSupportPoweredFast(x, y, z int, meta buStateMeta) bool {
	var sup BlockPos
	if meta.flags&buFlagRedstoneWallTorch != 0 {
		if meta.supportDir >= 6 {
			return false
		}
		off := buDirOffsets[meta.supportDir]
		sup = BlockPos{X: x + off[0], Y: y + off[1], Z: z + off[2]}
	} else {
		sup = BlockPos{X: x, Y: y - 1, Z: z}
	}
	return c.isTorchSupportPoweredAtPos(x, y, z, sup)
}

func (c *Cache) isTorchSupportPoweredAtPos(x, y, z int, sup BlockPos) bool {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	if sup.Y < r.minY || sup.Y >= r.maxY {
		r.release()
		return false
	}
	// If the support block itself emits signal into the torch (e.g. a target block,
	// daylight detector, or jukebox), the torch is inverted.
	supState := r.get(sup.X, sup.Y, sup.Z)
	if c.emittedSignalFromStateR(&r, supState, sup.X, sup.Y, sup.Z, x, y, z, false, false) > 0 {
		r.release()
		return true
	}
	// Check if the support block receives power from any neighbor OTHER than this torch.
	powered := c.bestNeighborSignalExcludingR(&r, sup.X, sup.Y, sup.Z, BlockPos{X: x, Y: y, Z: z}, true) > 0
	r.release()
	return powered
}

func (c *Cache) evaluateRedstoneTorchAt(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) bool {
	ensureBlockUpdateTables()
	if int(state) < totalBlockStates {
		return c.evaluateRedstoneTorchFast(x, y, z, state, buStateTable[state], res)
	}
	return false
}

func (c *Cache) evaluateRedstoneTorchFast(x, y, z int, state uint16, meta buStateMeta, res *BlockUpdateResult) bool {
	wantLit := !c.isTorchSupportPoweredFast(x, y, z, meta)
	curLit := meta.flags&buFlagPoweredOrLit != 0
	if wantLit == curLit {
		return false
	}
	if wantLit && c.IsRedstoneTorchBurnedOutAt(x, y, z) {
		if !c.HasPendingBlockUpdate(x, y, z, UpdateRedstone) {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, RedstoneTorchBurnoutRestartDelay)
		}
		return false
	}
	nextState := meta.toggleState
	if nextState == 0 {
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
	return c.repeaterInputSignalOffset(x, y, z, inDX, inDZ)
}

func (c *Cache) repeaterInputSignalOffset(x, y, z, inDX, inDZ int) int {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	sig := c.repeaterInputSignalOffsetR(&r, x, y, z, inDX, inDZ)
	r.release()
	return sig
}

func (c *Cache) repeaterInputSignalOffsetR(r *localBlockReader, x, y, z, inDX, inDZ int) int {
	ix, iy, iz := x+inDX, y, z+inDZ
	if iy < r.minY || iy >= r.maxY {
		return 0
	}
	inState := r.get(ix, iy, iz)
	if int(inState) < totalBlockStates && buStateTable[inState].flags&buFlagRedstoneWire != 0 {
		return int(buStateTable[inState].rsPower)
	}
	return c.signalFromNeighborExcludingR(r, ix, iy, iz, x, y, z, BlockPos{X: x, Y: y, Z: z}, true)
}

func (c *Cache) isRepeaterLockedAt(x, y, z int, facing string) bool {
	outDX, outDZ := RepeaterOutputOffset(facing)
	return c.isRepeaterLockedAtOffset(x, y, z, outDX, outDZ)
}

func (c *Cache) isRepeaterLockedAtOffset(x, y, z, outDX, outDZ int) bool {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	locked := c.isRepeaterLockedAtOffsetR(&r, x, y, z, outDX, outDZ)
	r.release()
	return locked
}

func (c *Cache) isRepeaterLockedAtOffsetR(r *localBlockReader, x, y, z, outDX, outDZ int) bool {
	var sides [2][2]int
	if outDX != 0 {
		sides = [2][2]int{{0, -1}, {0, 1}}
	} else {
		sides = [2][2]int{{-1, 0}, {1, 0}}
	}
	for _, sd := range sides {
		sx, sz := x+sd[0], z+sd[1]
		sState := r.get(sx, y, sz)
		if int(sState) >= totalBlockStates {
			continue
		}
		sm := buStateTable[sState]
		if sm.flags&(buFlagRepeater|buFlagComparator) == 0 || sm.flags&buFlagPoweredOrLit == 0 {
			continue
		}
		if sm.rsDir < 6 {
			off := buDirOffsets[sm.rsDir]
			if sx+off[0] == x && sz+off[2] == z {
				return true
			}
		}
	}
	return false
}

func (c *Cache) evaluateRepeaterOnNeighbor(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	ensureBlockUpdateTables()
	if int(state) < totalBlockStates {
		c.evaluateRepeaterOnNeighborFast(x, y, z, state, buStateTable[state], res)
	}
}

func (c *Cache) evaluateRepeaterOnNeighborFast(x, y, z int, state uint16, meta buStateMeta, res *BlockUpdateResult) {
	outDX, outDZ := 0, 1
	if meta.rsDir < 6 {
		off := buDirOffsets[meta.rsDir]
		outDX, outDZ = off[0], off[2]
	}
	r := c.newLocalBlockReader()
	locked := c.isRepeaterLockedAtOffsetR(&r, x, y, z, outDX, outDZ)
	var shouldTurnOn bool
	if !locked {
		shouldTurnOn = c.repeaterInputSignalOffsetR(&r, x, y, z, -outDX, -outDZ) > 0
	}
	r.release()

	wasLocked := meta.flags&buFlagLockedOrSubtract != 0
	curState := state
	if wasLocked != locked && meta.auxState != 0 {
		if c.setBlockRecorded(x, y, z, meta.auxState, res) {
			curState = meta.auxState
		}
	}
	if locked {
		return
	}
	isPowered := meta.flags&buFlagPoweredOrLit != 0
	if isPowered != shouldTurnOn {
		c.ScheduleBlockUpdateWithPriority(x, y, z, UpdateRedstone, int(meta.extraByte), c.RepeaterTickPriority(x, y, z, curState))
	}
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
	if c == nil || !c.inYBounds(y) {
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
	if c == nil || !c.inYBounds(y) {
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
	if c == nil || !c.inYBounds(y) {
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
	if c == nil || !c.inYBounds(y) {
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

// CalibratedSculkSensorInputPower returns the calibration redstone signal (0..15)
// entering the amethyst input side (`facing.getOpposite()`) of a
// `minecraft:calibrated_sculk_sensor` at (x, y, z), matching
// `CalibratedSculkSensorBlockEntity$VibrationUser.getBackSignal` in 26.1.2.jar
// (`level.getSignal(pos.relative(facing.getOpposite()), facing.getOpposite())`).
// When the returned value is 0, the calibrated sculk sensor accepts all
// vibration frequencies (1..15); when it is 1..15, only vibrations of that
// exact frequency are accepted.
func (c *Cache) CalibratedSculkSensorInputPower(x, y, z int) int {
	if c == nil || !c.inYBounds(y) {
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
	if !c.inYBounds(iy) {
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
	if c == nil || !c.inYBounds(y) {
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
