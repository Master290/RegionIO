// Redstone-actuated mechanisms, interaction and scheduled-tick dispatch,
// doors, trapdoors, note blocks, dispensers, droppers, hoppers, rails,
// crafters, piston push rules, and chunk runtime tick/NBT persistence.

package world

import (
	"strconv"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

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

// ToggleDoor toggles the open state of a non-iron door at (x, y, z) (updating
// both upper and lower halves).
func (c *Cache) ToggleDoor(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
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
	if !c.inYBounds(y) {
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
	if !c.inYBounds(y) {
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
	ensureBlockUpdateTables()
	if !c.inYBounds(y) {
		return
	}
	c.stepRedstoneUpdateWithState(x, y, z, c.GetBlock(x, y, z), res)
}

func (c *Cache) stepRedstoneUpdateWithState(x, y, z int, state uint16, res *BlockUpdateResult) {
	if int(state) >= totalBlockStates {
		return
	}
	meta := buStateTable[state]
	switch meta.redstoneTickKind {
	case rsTickButton:
		if meta.flags&buFlagPoweredOrLit != 0 {
			if meta.flags&buFlagProjectileButton != 0 && c.hasProjectileInButton(x, y, z) {
				c.RescheduleBlockUpdate(x, y, z, UpdateRedstone, int(meta.extraByte))
				return
			}
			if nextState := meta.toggleState; nextState != 0 {
				if c.setBlockRecorded(x, y, z, nextState, res) {
					c.propagateRedstoneAround(x, y, z, state, nextState, res)
				}
			}
		}

	case rsTickPressurePlate:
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
		if meta.flags&buFlagWeightedPlate != 0 {
			if meta.rsPower != 0 {
				nextState = meta.toggleState
			}
		} else if meta.flags&buFlagPoweredOrLit != 0 {
			nextState = meta.toggleState
		}
		if nextState != 0 && nextState != state && c.setBlockRecorded(x, y, z, nextState, res) {
			c.propagateRedstoneAround(x, y, z, state, nextState, res)
		}

	case rsTickRedstoneLamp:
		if meta.flags&buFlagPoweredOrLit != 0 && !c.IsBlockPowered(x, y, z) {
			if nextState := meta.toggleState; nextState != 0 {
				c.setBlockRecorded(x, y, z, nextState, res)
			}
		}

	case rsTickObserver:
		c.stepObserverUpdate(x, y, z, state, stateByIDTable[state], res)

	case rsTickTarget:
		if meta.rsPower != 0 && meta.toggleState != 0 {
			if c.setBlockRecorded(x, y, z, meta.toggleState, res) {
				c.propagateRedstoneAround(x, y, z, state, meta.toggleState, res)
			}
		}

	case rsTickLightningRod:
		if meta.flags&buFlagPoweredOrLit != 0 && meta.toggleState != 0 {
			if c.setBlockRecorded(x, y, z, meta.toggleState, res) {
				c.propagateRedstoneAround(x, y, z, state, meta.toggleState, res)
			}
		}

	case rsTickTripwire:
		c.stepTripwireUpdate(x, y, z, state, stateByIDTable[state], res)

	case rsTickTripwireHook:
		c.stepTripwireHookUpdate(x, y, z, state, stateByIDTable[state], res)

	case rsTickPiston:
		c.stepPistonUpdate(x, y, z, state, stateByIDTable[state], res)

	case rsTickRepeater:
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
		curMeta := meta
		if wasLocked != locked && curMeta.auxState != 0 {
			if c.setBlockRecorded(x, y, z, curMeta.auxState, res) {
				curState = curMeta.auxState
				curMeta = buStateTable[curState]
			}
		}
		if locked {
			return
		}
		wasPowered := curMeta.flags&buFlagPoweredOrLit != 0
		if wasPowered && !shouldTurnOn {
			if s2 := curMeta.toggleState; s2 != 0 {
				if c.setBlockRecorded(x, y, z, s2, res) {
					c.propagateRedstoneAround(x, y, z, curState, s2, res)
				}
			}
		} else if !wasPowered {
			if s2 := curMeta.toggleState; s2 != 0 {
				if c.setBlockRecorded(x, y, z, s2, res) {
					c.propagateRedstoneAround(x, y, z, curState, s2, res)
				}
			}
			// If the input pulse already ended before this tick fired, schedule the turn-off tick
			// with TickPriorityVeryHigh (-2), matching DiodeBlock.tick in vanilla 26.1.2.
			if !shouldTurnOn {
				c.ScheduleBlockUpdateWithPriority(x, y, z, UpdateRedstone, int(curMeta.extraByte), TickPriorityVeryHigh)
			}
		}

	case rsTickComparator:
		out := c.computeComparatorOutputFast(x, y, z, meta)
		wantPowered := out > 0
		curPowered := meta.flags&buFlagPoweredOrLit != 0
		curState := state
		if curPowered != wantPowered && meta.toggleState != 0 {
			if c.setBlockRecorded(x, y, z, meta.toggleState, res) {
				curState = meta.toggleState
			}
		}
		c.propagateRedstoneAround(x, y, z, state, curState, res)

	case rsTickRedstoneTorch:
		if c.evaluateRedstoneTorchFast(x, y, z, state, meta, res) {
			newState := c.GetBlock(x, y, z)
			c.propagateRedstoneAround(x, y, z, state, newState, res)
		}

	case rsTickDispenser:
		c.fireDispenserAt(x, y, z, stateByIDTable[state].Name == "minecraft:dropper")

	case rsTickCrafter:
		c.fireCrafterAt(x, y, z)

	case rsTickCommandBlock:
		c.stepCommandBlockUpdate(x, y, z, state, stateByIDTable[state], res)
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

func (c *Cache) evaluateDoorRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	half := info.Properties["half"]
	lowerY := y
	upperY := y + 1
	if half == "upper" {
		lowerY = y - 1
		upperY = y
	}
	if lowerY < c.minY() || upperY >= c.maxY() {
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
		if !c.inYBounds(dy) {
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

func isPistonDestroyOnPush(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagPistonDestroyOnPush != 0
}

func canPistonPushBlock(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagCanPistonPush != 0
}

// IsDispenserOrDropper reports whether state is `minecraft:dispenser` or `minecraft:dropper`.
func IsDispenserOrDropper(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagDispenserOrDropper != 0
}

// IsDispenserPowered reports whether a dispenser or dropper at (x, y, z)
// receives redstone power directly or via quasi-connectivity from (x, y+1, z),
// matching vanilla DispenserBlock.neighborChanged.
func (c *Cache) IsDispenserPowered(x, y, z int) bool {
	if c == nil || !c.inYBounds(y) {
		return false
	}
	if c.IsBlockPowered(x, y, z) {
		return true
	}
	if y+1 < c.maxY() && c.IsBlockPowered(x, y+1, z) {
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
					if c.inYBounds(my) && isConductiveSolidBlock(c.GetBlock(mx, my, mz)) {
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
	if c == nil || !c.inYBounds(y) {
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
	if c == nil || !c.inYBounds(y) {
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
var (
	recoverableBlockStateOnce sync.Once
	recoverableBlockStateLUT  [65536]uint8 // 0=skip, 1=recoverable non-source, 2=fluid source (lvl=0)
)

func initRecoverableBlockStateLUT() {
	for id := 1; id < 65536; id++ {
		st := uint16(id)
		info, ok := stateByID(st)
		if !ok {
			continue
		}
		name := info.Name
		props := info.Properties
		switch {
		case name == "minecraft:observer",
			strings.HasSuffix(name, "_button"),
			strings.HasSuffix(name, "lightning_rod"),
			name == "minecraft:tripwire",
			name == "minecraft:tripwire_hook":
			if props["powered"] == "true" {
				recoverableBlockStateLUT[id] = 1
			}
		case name == "minecraft:target":
			if p, _ := strconv.Atoi(props["power"]); p > 0 {
				recoverableBlockStateLUT[id] = 1
			}
		case strings.HasSuffix(name, "_pressure_plate"):
			p, _ := strconv.Atoi(props["power"])
			if props["powered"] == "true" || p > 0 {
				recoverableBlockStateLUT[id] = 1
			}
		case name == "minecraft:redstone_lamp":
			if props["lit"] == "true" {
				recoverableBlockStateLUT[id] = 1
			}
		case name == "minecraft:repeater":
			if props["locked"] != "true" {
				recoverableBlockStateLUT[id] = 1
			}
		case name == "minecraft:comparator",
			name == "minecraft:redstone_torch",
			name == "minecraft:redstone_wall_torch",
			name == "minecraft:frosted_ice",
			name == "minecraft:fire",
			name == "minecraft:repeating_command_block":
			recoverableBlockStateLUT[id] = 1
		default:
			if IsFallingBlock(st) {
				recoverableBlockStateLUT[id] = 1
			} else if _, lvl, isFluid := isStandaloneFluidBlock(st); isFluid {
				if lvl > 0 {
					recoverableBlockStateLUT[id] = 1
				} else {
					recoverableBlockStateLUT[id] = 2
				}
			}
		}
	}
}

func (c *Cache) getLoadedBlockOrNonAir(x, y, z int) uint16 {
	if c == nil || !c.inYBounds(y) {
		return StateStone
	}
	ch := c.LoadedChunk(int32(x>>4), int32(z>>4))
	if ch == nil {
		// Do not force-generate unloaded neighbor chunks during chunk-load recovery.
		return StateStone
	}
	ch.mu.RLock()
	st := ch.getBlock(x, y, z)
	ch.mu.RUnlock()
	return st
}

// RecoverChunkActiveBlockTicks scans all blocks in currently loaded chunk (cx, cz)
// after chunk load/reload and ensures that any block in an active transient or
// timed state (powered buttons, observers, target blocks, lightning rods,
// tripwires, pressure plates, unpowered lit redstone lamps, mismatched repeaters,
// comparators, redstone torches, frosted ice, fire, unsupported falling blocks,
// and flowing fluids) has its corresponding scheduled tick queued if not already pending.
func (c *Cache) RecoverChunkActiveBlockTicks(cx, cz int32) int {
	if c == nil {
		return 0
	}
	recoverableBlockStateOnce.Do(initRecoverableBlockStateLUT)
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

	minY, maxY := c.yBounds()
	ch.mu.RLock()
	startSec, endSec := ch.sectionBounds()
	for secIdx := startSec; secIdx < endSec; secIdx++ {
		sec := ch.sections[secIdx]
		if sec == nil {
			continue
		}
		secBaseY := MinY + secIdx*16
		for ly := 0; ly < 16; ly++ {
			y := secBaseY + ly
			if y < minY || y >= maxY {
				continue
			}
			for lz := 0; lz < 16; lz++ {
				z := baseZ + lz
				for lx := 0; lx < 16; lx++ {
					x := baseX + lx
					st := ch.getBlock(x, y, z)
					kind := recoverableBlockStateLUT[st]
					if kind == 0 {
						continue
					}
					if kind == 2 {
						// Fluid source block (level=0): fast-skip interior blocks completely surrounded by non-air.
						if lx > 0 && lx < 15 && lz > 0 && lz < 15 && y > minY &&
							ch.getBlock(x, y-1, z) != 0 &&
							ch.getBlock(x-1, y, z) != 0 &&
							ch.getBlock(x+1, y, z) != 0 &&
							ch.getBlock(x, y, z-1) != 0 &&
							ch.getBlock(x, y, z+1) != 0 {
							continue
						}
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
					if cb.y > minY && c.getLoadedBlockOrNonAir(cb.x, cb.y-1, cb.z) == 0 {
						needsTick = true
					} else {
						for _, d := range cardinalDirs {
							if c.getLoadedBlockOrNonAir(cb.x+d.dx, cb.y, cb.z+d.dz) == 0 {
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
