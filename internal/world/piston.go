package world

import (
	"strings"
	"sync"
)

// PistonTickDelay is the vanilla duration (2 game ticks = 1 redstone tick)
// for a piston or sticky piston to extend or retract (`TICKS_TO_EXTEND = 2`).
const PistonTickDelay = 2

// Vanilla `PistonBaseBlock` BlockEvent trigger IDs (`TRIGGER_EXTEND`,
// `TRIGGER_CONTRACT`, `TRIGGER_DROP`).
const (
	PistonTriggerExtend   byte = 0
	PistonTriggerContract byte = 1
	PistonTriggerDrop     byte = 2
)

type pistonActionKind uint8

const (
	pistonActionNone pistonActionKind = iota
	pistonActionExtend
	pistonActionRetract
)

type pistonStateEntry struct {
	pulseStartTick    uint64
	lastExtendedTick  uint64
	pushedOnThisPulse bool
	pendingAction     pistonActionKind
	spitOnRetract     bool
}

type pistonRuntimeTracker struct {
	mu              sync.Mutex
	entries         map[BlockPos]*pistonStateEntry
	movingBlocks    map[BlockPos]PistonMovingBlockEntity
	inShortPulseEnd bool
}

func (c *Cache) setInShortPulseEnd(v bool) {
	tr := c.pistonTracker()
	tr.mu.Lock()
	tr.inShortPulseEnd = v
	tr.mu.Unlock()
}

var (
	pistonTrackers             sync.Map // map[*Cache]*pistonRuntimeTracker
	pistonBlockEventHandlers   sync.Map // map[*Cache]func(pistonPos BlockPos, isSticky bool, actionID byte, facing string)
	pistonMoveEntitiesHandlers sync.Map // map[*Cache]func(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16)
	pistonDestroyBlockHandlers sync.Map // map[*Cache]func(pos BlockPos, oldState uint16)
)

func init() {
	registerCacheCleanup(func(c *Cache) {
		pistonTrackers.Delete(c)
		pistonBlockEventHandlers.Delete(c)
		pistonMoveEntitiesHandlers.Delete(c)
		pistonDestroyBlockHandlers.Delete(c)
	})
}

func (c *Cache) pistonTracker() *pistonRuntimeTracker {
	if v, ok := pistonTrackers.Load(c); ok {
		return v.(*pistonRuntimeTracker)
	}
	created := &pistonRuntimeTracker{
		entries:      make(map[BlockPos]*pistonStateEntry),
		movingBlocks: make(map[BlockPos]PistonMovingBlockEntity),
	}
	actual, _ := pistonTrackers.LoadOrStore(c, created)
	return actual.(*pistonRuntimeTracker)
}

func (t *pistonRuntimeTracker) getOrCreate(pos BlockPos) *pistonStateEntry {
	e, ok := t.entries[pos]
	if !ok {
		e = &pistonStateEntry{}
		t.entries[pos] = e
	}
	return e
}

// ClearPistonRuntimeAt removes any runtime state tracker entry for a piston at (x, y, z).
func (c *Cache) ClearPistonRuntimeAt(x, y, z int) {
	if c == nil {
		return
	}
	if v, ok := pistonTrackers.Load(c); ok && v != nil {
		tr := v.(*pistonRuntimeTracker)
		tr.mu.Lock()
		delete(tr.entries, BlockPos{X: x, Y: y, Z: z})
		tr.mu.Unlock()
	}
}

// SetPistonBlockEventListener registers an optional callback invoked once per
// piston `BlockEvent` (`actionID`: 0 = extend, 1 = retract, 2 = drop/retract)
// so the server can broadcast `ClientboundBlockEventPacket`, piston sounds, and
// game events at `pistonPos`.
func (c *Cache) SetPistonBlockEventListener(fn func(pistonPos BlockPos, isSticky bool, actionID byte, facing string)) {
	if fn == nil {
		pistonBlockEventHandlers.Delete(c)
		return
	}
	pistonBlockEventHandlers.Store(c, fn)
}

func (c *Cache) notifyPistonBlockEvent(pistonPos BlockPos, isSticky bool, actionID byte, facing string) {
	if v, ok := pistonBlockEventHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, bool, byte, string)); ok && fn != nil {
			fn(pistonPos, isSticky, actionID, facing)
		}
	}
}

// SetPistonMoveEntitiesListener registers an optional callback invoked when a
// `moving_piston` (`PistonMovingBlockEntity`) translates so colliding entities
// (and entities stuck to horizontal honey blocks) are pushed and bounced on slime.
func (c *Cache) SetPistonMoveEntitiesListener(fn func(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16)) {
	if fn == nil {
		pistonMoveEntitiesHandlers.Delete(c)
		return
	}
	pistonMoveEntitiesHandlers.Store(c, fn)
}

func (c *Cache) notifyPistonMoveEntities(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16) {
	if v, ok := pistonMoveEntitiesHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, string, bool, []BlockPos, []uint16)); ok && fn != nil {
			fn(pistonPos, dir, extending, movedBlocks, movedStates)
		}
	}
}

// SetPistonDestroyBlockListener registers an optional callback invoked when a
// fragile block (`PushReaction.DESTROY`, such as plants, torches, redstone
// components, shulker boxes, or `minecraft:decorated_pot`) is broken by a pushing piston.
func (c *Cache) SetPistonDestroyBlockListener(fn func(pos BlockPos, oldState uint16)) {
	if fn == nil {
		pistonDestroyBlockHandlers.Delete(c)
		return
	}
	pistonDestroyBlockHandlers.Store(c, fn)
}

func (c *Cache) notifyOrRecordPistonDestroyDrops(pos BlockPos, oldState uint16, res *BlockUpdateResult) {
	if v, ok := pistonDestroyBlockHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, uint16)); ok && fn != nil {
			fn(pos, oldState)
			return
		}
	}
	if res == nil || isAirState(oldState) {
		return
	}
	info, ok := stateByID(oldState)
	if !ok {
		return
	}
	if strings.HasSuffix(info.Name, "_bed") && info.Properties["part"] == "head" {
		return
	}
	if strings.HasSuffix(info.Name, "_door") && !strings.HasSuffix(info.Name, "_trapdoor") && info.Properties["half"] == "upper" {
		return
	}
	if isDoubleHeightPlantName(info.Name) && info.Properties["half"] == "upper" {
		return
	}
	for _, st := range c.evaluateFluidOrSpongeBlockDrops(oldState) {
		if !st.IsEmpty() {
			res.Drops = append(res.Drops, BlockPosDrop{Pos: pos, Stack: st})
		}
	}
}

// --- Piston Evaluation (`checkIfExtend`), `triggerEvent`, & `moveBlocks` ---

func (c *Cache) evaluatePistonRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) []BlockPos {
	facing := info.Properties["facing"]
	if facing == "" {
		facing = "north"
	}
	isExtended := info.Properties["extended"] == "true"
	isPowered := c.IsPistonPowered(x, y, z, facing)

	if isPowered && !isExtended {
		if _, _, ok := c.ResolvePistonStructure(x, y, z, facing, true); ok {
			return c.triggerPistonEvent(x, y, z, state, info, PistonTriggerExtend, facing, res)
		}
		return nil
	}

	if !isPowered && isExtended {
		dx, dy, dz, ok := directionOffset3D(facing)
		if !ok {
			return nil
		}
		actionID := PistonTriggerContract
		f2x, f2y, f2z := x+2*dx, y+2*dy, z+2*dz
		if f2y >= c.minY() && f2y < c.maxY() {
			f2State := c.GetBlock(f2x, f2y, f2z)
			if f2Info, ok := stateByID(f2State); ok &&
				f2Info.Name == "minecraft:moving_piston" &&
				f2Info.Properties["facing"] == facing {
				if pmbe, hasBE := c.GetPistonMovingBlockEntityAt(f2x, f2y, f2z); hasBE && pmbe.Extending {
					now := c.CurrentBlockTick()
					if pmbe.ProgressO < 0.5 || pmbe.LastTicked == now || c.isHandlingBlockTick() {
						actionID = PistonTriggerDrop
					}
				}
			}
		}
		return c.triggerPistonEvent(x, y, z, state, info, actionID, facing, res)
	}

	return nil
}

func (c *Cache) stepPistonUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	// Legacy scheduled piston ticks (e.g. imported from older runtime snapshots)
	// re-run checkIfExtend cleanly.
	affected := c.evaluatePistonRedstone(x, y, z, state, info, res)
	for _, p := range affected {
		cur := c.GetBlock(p.X, p.Y, p.Z)
		c.propagateRedstoneAround(p.X, p.Y, p.Z, cur, cur, res)
	}
}

func (c *Cache) tryExtendPiston(x, y, z int, state uint16, facing string, isSticky bool, res *BlockUpdateResult) []BlockPos {
	movedAffected, ok := c.pistonMoveBlocks(x, y, z, facing, isSticky, true, c.currentMovingPistonCreatedTick(), res)
	if !ok {
		return nil
	}
	affected := append([]BlockPos(nil), movedAffected...)
	pistonPos := BlockPos{X: x, Y: y, Z: z}
	if extState, ok := withStateProperty(state, "extended", "true"); ok {
		c.setBlockRecorded(x, y, z, extState, res)
		c.notifyObserversOfChangeAt(x, y, z, state, extState)
		affected = append(affected, pistonPos)
	}
	c.notifyPistonBlockEvent(pistonPos, isSticky, PistonTriggerExtend, facing)
	for _, pos := range affected {
		c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
		c.scheduleAround(pos.X, pos.Y, pos.Z)
	}
	return affected
}

func (c *Cache) retractPiston(x, y, z int, state uint16, facing string, isSticky bool, res *BlockUpdateResult) []BlockPos {
	return c.retractPistonWithOption(x, y, z, state, facing, isSticky, false, res)
}

func (c *Cache) retractPistonWithOption(x, y, z int, state uint16, facing string, isSticky bool, spitBlock bool, res *BlockUpdateResult) []BlockPos {
	info, _ := stateByID(state)
	actionID := PistonTriggerContract
	if spitBlock {
		actionID = PistonTriggerDrop
	}
	return c.triggerPistonEvent(x, y, z, state, info, actionID, facing, res)
}

func (c *Cache) currentMovingPistonCreatedTick() uint64 {
	if c.isHandlingBlockTick() {
		return c.CurrentBlockTick()
	}
	return 0
}

// triggerPistonEvent ports vanilla 26.1.2 `PistonBaseBlock.triggerEvent`.
func (c *Cache) triggerPistonEvent(x, y, z int, state uint16, info stateName, actionID byte, paramFacing string, res *BlockUpdateResult) []BlockPos {
	curAtBase := c.GetBlock(x, y, z)
	curInfo, ok := stateByID(curAtBase)
	if !ok || (curInfo.Name != "minecraft:piston" && curInfo.Name != "minecraft:sticky_piston") {
		return nil
	}
	state = curAtBase
	info = curInfo
	if actionID == PistonTriggerExtend && info.Properties["extended"] == "true" {
		return nil
	}
	if (actionID == PistonTriggerContract || actionID == PistonTriggerDrop) && info.Properties["extended"] != "true" {
		return nil
	}
	facing := info.Properties["facing"]
	if facing == "" {
		facing = "north"
	}
	isSticky := info.Name == "minecraft:sticky_piston"
	dx, dy, dz, ok := directionOffset3D(facing)
	if !ok {
		return nil
	}

	// Re-verify signal (`PistonBaseBlock.triggerEvent` lines 324-351):
	hasSignal := c.IsPistonPowered(x, y, z, facing)
	if hasSignal && (actionID == PistonTriggerContract || actionID == PistonTriggerDrop) {
		if extState, ok := withStateProperty(state, "extended", "true"); ok {
			c.setBlockRecorded(x, y, z, extState, res)
		}
		return nil
	}
	if !hasSignal && actionID == PistonTriggerExtend {
		return nil
	}

	var affected []BlockPos
	pistonPos := BlockPos{X: x, Y: y, Z: z}
	createdTick := c.currentMovingPistonCreatedTick()

	if actionID == PistonTriggerExtend {
		movedAffected, ok := c.pistonMoveBlocks(x, y, z, facing, isSticky, true, createdTick, res)
		if !ok {
			return nil
		}
		affected = append(affected, movedAffected...)
		if extState, ok := withStateProperty(state, "extended", "true"); ok {
			c.setBlockRecorded(x, y, z, extState, res)
			c.notifyObserversOfChangeAt(x, y, z, state, extState)
			affected = append(affected, pistonPos)
		}
		c.notifyPistonBlockEvent(pistonPos, isSticky, PistonTriggerExtend, facing)
		for _, pos := range affected {
			c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
			c.scheduleAround(pos.X, pos.Y, pos.Z)
		}
		return affected
	}

	if actionID == PistonTriggerContract || actionID == PistonTriggerDrop {
		hx, hy, hz := x+dx, y+dy, z+dz
		headPos := BlockPos{X: hx, Y: hy, Z: hz}
		if hy >= c.minY() && hy < c.maxY() {
			if headBE, hasHeadBE := c.GetPistonMovingBlockEntityAt(hx, hy, hz); hasHeadBE {
				c.finalizeMovingPistonEarly(hx, hy, hz, headBE, res)
				affected = append(affected, headPos)
			}
		}

		// Place retracting source `moving_piston` at the piston base `(x, y, z)` itself:
		baseFacing := paramFacing
		if baseFacing == "" {
			baseFacing = facing
		}
		retractedBase, ok := nameToStateID(info.Name, map[string]string{
			"facing":   baseFacing,
			"extended": "false",
		})
		if !ok {
			retractedBase = state
		}
		mpBaseState := MovingPistonBlockState(facing, isSticky)
		c.setBlockRecorded(x, y, z, mpBaseState, res)
		baseBE := NewPistonMovingBlockEntity(x, y, z, retractedBase, facing, false, true)
		baseBE.createdInTick = createdTick
		c.setPistonMovingBlockEntityInternal(baseBE, false)
		c.notifyObserversOfChangeAt(x, y, z, state, mpBaseState)
		affected = append(affected, pistonPos)

		if isSticky {
			f2x, f2y, f2z := x+2*dx, y+2*dy, z+2*dz
			f2Pos := BlockPos{X: f2x, Y: f2y, Z: f2z}
			dropped := false
			if f2y >= c.minY() && f2y < c.maxY() {
				f2State := c.GetBlock(f2x, f2y, f2z)
				if IsMovingPistonBlock(f2State) {
					if pmbe2, hasBE := c.GetPistonMovingBlockEntityAt(f2x, f2y, f2z); hasBE &&
						pmbe2.Facing == facing && pmbe2.Extending {
						// Sticky piston short-pulse block spitting (`pmbe.finalTick()`):
						// finalize the extending block at `pos + 2*facing` in place and
						// retract the head without pulling it back!
						c.finalizeMovingPistonEarly(f2x, f2y, f2z, pmbe2, res)
						affected = append(affected, f2Pos)
						dropped = true
					}
				}
				if !dropped {
					pullDir := oppositeDirection(facing)
					if actionID == PistonTriggerContract &&
						!isAirState(f2State) &&
						c.CanPistonPushBlockAt(f2x, f2y, f2z, f2State, pullDir, false, facing) &&
						(!isPistonDestroyOnPush(f2State) && !IsGlazedTerracotta(f2State)) {
						pulledAffected, _ := c.pistonMoveBlocks(x, y, z, facing, isSticky, false, createdTick, res)
						affected = append(affected, pulledAffected...)
					} else if hy >= c.minY() && hy < c.maxY() {
						oldHead := c.GetBlock(hx, hy, hz)
						if !isAirState(oldHead) {
							c.RemovePistonMovingBlockEntityAt(hx, hy, hz)
							c.setBlockRecorded(hx, hy, hz, StateAir, res)
							c.notifyObserversOfChangeAt(hx, hy, hz, oldHead, StateAir)
							affected = append(affected, headPos)
						}
					}
				}
			}
		} else if hy >= c.minY() && hy < c.maxY() {
			oldHead := c.GetBlock(hx, hy, hz)
			if !isAirState(oldHead) {
				c.RemovePistonMovingBlockEntityAt(hx, hy, hz)
				c.setBlockRecorded(hx, hy, hz, StateAir, res)
				c.notifyObserversOfChangeAt(hx, hy, hz, oldHead, StateAir)
				affected = append(affected, headPos)
			}
		}

		c.notifyPistonBlockEvent(pistonPos, isSticky, actionID, facing)
		for _, pos := range affected {
			c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
			c.scheduleAround(pos.X, pos.Y, pos.Z)
		}
		return affected
	}

	return nil
}

// finalizeMovingPistonEarly ports `PistonMovingBlockEntity.finalTick()` as
// invoked inside `PistonBaseBlock.triggerEvent`: source pistons become `AIR`,
// while non-source moving blocks immediately place their `MovedState`.
func (c *Cache) finalizeMovingPistonEarly(x, y, z int, be PistonMovingBlockEntity, res *BlockUpdateResult) {
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	curState := c.GetBlock(x, y, z)
	if !IsMovingPistonBlock(curState) {
		return
	}
	var nextState uint16
	if be.IsSourcePiston {
		nextState = StateAir
	} else {
		nextState = be.FinalBlockState()
	}
	if c.setBlockRecorded(x, y, z, nextState, res) {
		c.scheduleAround(x, y, z)
		c.notifyObserversOfChangeAt(x, y, z, curState, nextState)
		if isBlockNamed(nextState, "minecraft:observer") {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ObserverTickDelay)
		}
	}
}

// pistonMoveBlocks ports vanilla 26.1.2 `PistonBaseBlock.moveBlocks`.
func (c *Cache) pistonMoveBlocks(x, y, z int, facing string, isSticky, extending bool, createdTick uint64, res *BlockUpdateResult) ([]BlockPos, bool) {
	fdx, fdy, fdz, ok := directionOffset3D(facing)
	if !ok {
		return nil, false
	}
	hx, hy, hz := x+fdx, y+fdy, z+fdz
	headPos := BlockPos{X: hx, Y: hy, Z: hz}

	// When retracting, clear `piston_head` at `pos.relative(facing)` before resolving!
	if !extending && hy >= c.minY() && hy < c.maxY() {
		if isBlockNamed(c.GetBlock(hx, hy, hz), "minecraft:piston_head") {
			c.setBlockRecorded(hx, hy, hz, StateAir, res)
		}
	}

	toPush, toDestroy, canMove := c.ResolvePistonStructure(x, y, z, facing, extending)
	if !canMove {
		return []BlockPos{headPos}, false
	}

	moveDir := facing
	mdx, mdy, mdz := fdx, fdy, fdz
	if !extending {
		moveDir = oppositeDirection(facing)
		mdx, mdy, mdz = -fdx, -fdy, -fdz
	}
	_ = moveDir

	origStates := make([]uint16, len(toPush))
	origMap := make(map[BlockPos]uint16, len(toPush))
	for i, p := range toPush {
		st := c.GetBlock(p.X, p.Y, p.Z)
		origStates[i] = st
		origMap[p] = st
	}

	var affected []BlockPos

	// 1. Destroy fragile `toDestroy` blocks in reverse order (`size-1 .. 0`) with loot drops.
	for i := len(toDestroy) - 1; i >= 0; i-- {
		dp := toDestroy[i]
		oldSt := c.GetBlock(dp.X, dp.Y, dp.Z)
		if isAirState(oldSt) {
			continue
		}
		c.notifyOrRecordPistonDestroyDrops(dp, oldSt, res)
		c.setBlockRecorded(dp.X, dp.Y, dp.Z, StateAir, res)
		c.propagateMultiBlockPartnerBreak(dp.X, dp.Y, dp.Z, oldSt, res)
		if isBlockNamed(oldSt, "minecraft:tripwire") || isBlockNamed(oldSt, "minecraft:tripwire_hook") {
			c.recalculateTripwireAround(dp.X, dp.Y, dp.Z, oldSt, StateAir, res)
		}
		c.notifyObserversOfChangeAt(dp.X, dp.Y, dp.Z, oldSt, StateAir)
		affected = append(affected, dp)
		if sup, ok := redstoneSupportOf(dp.X, dp.Y, dp.Z, oldSt); ok {
			affected = append(affected, sup)
		}
	}

	// 2. Move `toPush` blocks in reverse order (`size-1 .. 0`), placing
	// `minecraft:moving_piston` + `PistonMovingBlockEntity` at each destination.
	mpDefault := MovingPistonBlockState(facing, false)
	for i := len(toPush) - 1; i >= 0; i-- {
		src := toPush[i]
		dst := BlockPos{X: src.X + mdx, Y: src.Y + mdy, Z: src.Z + mdz}
		delete(origMap, dst)

		c.CancelScheduledBlockUpdate(src.X, src.Y, src.Z, UpdateRedstone)
		movedSt := origStates[i]
		if isBlockNamed(movedSt, "minecraft:observer") {
			c.clearObserverStateAt(src)
			if unpowered, ok := withStateProperty(movedSt, "powered", "false"); ok {
				movedSt = unpowered
			}
		} else if isBlockNamed(movedSt, "minecraft:piston") || isBlockNamed(movedSt, "minecraft:sticky_piston") {
			c.ClearPistonRuntimeAt(src.X, src.Y, src.Z)
		}

		prevDst := c.GetBlock(dst.X, dst.Y, dst.Z)
		c.setBlockRecorded(dst.X, dst.Y, dst.Z, mpDefault, res)
		be := NewPistonMovingBlockEntity(dst.X, dst.Y, dst.Z, movedSt, facing, extending, false)
		be.createdInTick = createdTick
		c.setPistonMovingBlockEntityInternal(be, false)
		c.notifyObserversOfChangeAt(dst.X, dst.Y, dst.Z, prevDst, mpDefault)
		affected = append(affected, dst)
	}

	// 3. When extending, place source `moving_piston` (`piston_head`) at `headPos`.
	if extending {
		delete(origMap, headPos)
		headType := "normal"
		if isSticky {
			headType = "sticky"
		}
		headState, ok := nameToStateID("minecraft:piston_head", map[string]string{
			"facing": facing,
			"type":   headType,
			"short":  "false",
		})
		if !ok {
			return affected, false
		}
		mpHead := MovingPistonBlockState(facing, isSticky)
		prevHead := c.GetBlock(hx, hy, hz)
		c.setBlockRecorded(hx, hy, hz, mpHead, res)
		headBE := NewPistonMovingBlockEntity(hx, hy, hz, headState, facing, true, true)
		headBE.createdInTick = createdTick
		c.setPistonMovingBlockEntityInternal(headBE, false)
		c.notifyObserversOfChangeAt(hx, hy, hz, prevHead, mpHead)
		affected = append(affected, headPos)
	}

	// 4. Clear any source positions not overwritten by a destination `moving_piston`.
	for i := len(toPush) - 1; i >= 0; i-- {
		src := toPush[i]
		if oldSrcSt, stillUncovered := origMap[src]; stillUncovered {
			c.setBlockRecorded(src.X, src.Y, src.Z, StateAir, res)
			c.notifyObserversOfChangeAt(src.X, src.Y, src.Z, oldSrcSt, StateAir)
			affected = append(affected, src)
			if sup, ok := redstoneSupportOf(src.X, src.Y, src.Z, oldSrcSt); ok {
				affected = append(affected, sup)
			}
			delete(origMap, src)
		}
	}

	return affected, true
}
