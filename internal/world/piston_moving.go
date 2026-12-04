package world

import (
	"sort"
	"strings"

	"regionio/internal/nbt"
)

// --- MovingPistonBlock (`minecraft:moving_piston`) & PistonMovingBlockEntity (`id: "minecraft:piston"`) ---

// PistonBlockEntityID is the block entity type ID for `minecraft:moving_piston`
// in vanilla 26.1.2 (`BlockEntityType.PISTON` = `"minecraft:piston"`).
const PistonBlockEntityID = "minecraft:piston"

// IsMovingPistonBlock reports whether state is `minecraft:moving_piston`.
func IsMovingPistonBlock(state uint16) bool {
	return isBlockNamed(state, "minecraft:moving_piston")
}

// MovingPistonBlockState returns the block state ID for
// `minecraft:moving_piston[facing=...,type=normal|sticky]`.
func MovingPistonBlockState(facing string, isSticky bool) uint16 {
	normFacing := strings.ToLower(strings.TrimSpace(facing))
	switch normFacing {
	case "down", "up", "north", "south", "west", "east":
	default:
		normFacing = "north"
	}
	pType := "normal"
	if isSticky {
		pType = "sticky"
	}
	if st, ok := nameToStateID("minecraft:moving_piston", map[string]string{
		"facing": normFacing,
		"type":   pType,
	}); ok {
		return st
	}
	return StateAir
}

// PistonMovingBlockEntity represents a `PistonMovingBlockEntity` (`id: "minecraft:piston"`)
// attached to a `minecraft:moving_piston` block in vanilla 26.1.2.
type PistonMovingBlockEntity struct {
	X, Y, Z        int
	MovedState     uint16
	Facing         string
	Extending      bool
	IsSourcePiston bool
	Progress       float32
	ProgressO      float32
	LastTicked     uint64
	createdInTick  uint64
}

// NewPistonMovingBlockEntity constructs a PistonMovingBlockEntity matching
// vanilla MovingPistonBlock.newMovingBlockEntity.
func NewPistonMovingBlockEntity(x, y, z int, movedState uint16, facing string, extending, isSourcePiston bool) PistonMovingBlockEntity {
	normFacing := strings.ToLower(strings.TrimSpace(facing))
	if normFacing == "" {
		normFacing = "north"
	}
	return PistonMovingBlockEntity{
		X:              x,
		Y:              y,
		Z:              z,
		MovedState:     movedState,
		Facing:         normFacing,
		Extending:      extending,
		IsSourcePiston: isSourcePiston,
	}
}

// MovementDirection returns the direction in which the block is moving:
// `Facing` when extending, or `oppositeDirection(Facing)` when retracting,
// matching vanilla PistonMovingBlockEntity.getMovementDirection().
func (be PistonMovingBlockEntity) MovementDirection() string {
	if be.Extending {
		return be.Facing
	}
	return oppositeDirection(be.Facing)
}

// FinalBlockState computes the final block state placed when the moving piston
// block entity finishes its 2-tick interpolation, matching vanilla
// PistonMovingBlockEntity.tick:
//   - If IsSourcePiston && !Extending:
//   - if MovedState is a piston base (`piston` / `sticky_piston`), returns `extended="false"`;
//   - otherwise returns `StateAir`.
//   - If IsSourcePiston && Extending -> `minecraft:piston_head[facing=Facing,short=false,type=normal|sticky]`
//   - If !IsSourcePiston && IsMovingPistonBlock(MovedState) -> `StateAir`
//   - Otherwise -> `MovedState` with `waterlogged` stripped to `"false"`.
func (be PistonMovingBlockEntity) FinalBlockState() uint16 {
	if be.IsSourcePiston {
		if !be.Extending {
			if isBlockNamed(be.MovedState, "minecraft:piston") || isBlockNamed(be.MovedState, "minecraft:sticky_piston") {
				if retracted, ok := withStateProperty(be.MovedState, "extended", "false"); ok {
					return retracted
				}
				return be.MovedState
			}
			return StateAir
		}
		pType := "normal"
		if info, ok := stateByID(be.MovedState); ok {
			if info.Name == "minecraft:sticky_piston" || info.Properties["type"] == "sticky" {
				pType = "sticky"
			}
		}
		if st, ok := nameToStateID("minecraft:piston_head", map[string]string{
			"facing": be.Facing,
			"short":  "false",
			"type":   pType,
		}); ok {
			return st
		}
		return be.MovedState
	}
	if IsMovingPistonBlock(be.MovedState) {
		return StateAir
	}
	if isWaterloggedState(be.MovedState) {
		if unwaterlogged, ok := SetWaterlogged(be.MovedState, false); ok {
			return unwaterlogged
		}
	}
	return be.MovedState
}

// ActiveMovingPistonCount returns the number of active `PistonMovingBlockEntity`
// instances currently tracked on c.
func (c *Cache) ActiveMovingPistonCount() int {
	if c == nil {
		return 0
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return 0
	}
	tr := v.(*pistonRuntimeTracker)
	tr.mu.Lock()
	n := len(tr.movingBlocks)
	tr.mu.Unlock()
	return n
}

func (c *Cache) activeMovingPistonChunks() [][2]int32 {
	if c == nil {
		return nil
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return nil
	}
	tr := v.(*pistonRuntimeTracker)
	tr.mu.Lock()
	seen := make(map[[2]int32]bool)
	var out [][2]int32
	for pos := range tr.movingBlocks {
		ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
		if !seen[ck] {
			seen[ck] = true
			out = append(out, ck)
		}
	}
	tr.mu.Unlock()
	return out
}

func upsertRawBlockEntityOnChunk(ch *Chunk, comp *nbt.Compound, x, y, z int) {
	if ch == nil || comp == nil {
		return
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	for i, existing := range ch.rawBlockEntities {
		if existing != nil &&
			int(nbtAsInt(existing, "x")) == x &&
			int(nbtAsInt(existing, "y")) == y &&
			int(nbtAsInt(existing, "z")) == z {
			ch.rawBlockEntities[i] = CloneNBTCompound(comp)
			return
		}
	}
	ch.rawBlockEntities = append(ch.rawBlockEntities, CloneNBTCompound(comp))
}

func removePistonRawBlockEntityFromChunk(ch *Chunk, x, y, z int) {
	if ch == nil {
		return
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	dst := ch.rawBlockEntities[:0]
	for _, existing := range ch.rawBlockEntities {
		if existing == nil {
			continue
		}
		if int(nbtAsInt(existing, "x")) == x &&
			int(nbtAsInt(existing, "y")) == y &&
			int(nbtAsInt(existing, "z")) == z {
			if idTag, ok := existing.Get("id"); ok {
				if idStr, ok := idTag.(nbt.String); ok && (string(idStr) == PistonBlockEntityID || string(idStr) == "piston") {
					continue
				}
			}
		}
		dst = append(dst, existing)
	}
	ch.rawBlockEntities = dst
}

// SetPistonMovingBlockEntity places a `minecraft:moving_piston` block at
// (be.X, be.Y, be.Z) (if not already present) and registers its
// `PistonMovingBlockEntity` (`id: "minecraft:piston"`) in runtime storage and
// on the chunk's block_entities.
func (c *Cache) SetPistonMovingBlockEntity(be PistonMovingBlockEntity) {
	c.setPistonMovingBlockEntityInternal(be, true)
}

func (c *Cache) setPistonMovingBlockEntityInternal(be PistonMovingBlockEntity, ensureBlock bool) {
	if c == nil || be.Y < c.minY() || be.Y >= c.maxY() {
		return
	}
	if be.Facing == "" {
		be.Facing = "north"
	} else {
		be.Facing = strings.ToLower(strings.TrimSpace(be.Facing))
	}
	if ensureBlock {
		isSticky := false
		if info, ok := stateByID(be.MovedState); ok {
			if info.Name == "minecraft:sticky_piston" || info.Properties["type"] == "sticky" {
				isSticky = true
			}
		}
		cur := c.GetBlock(be.X, be.Y, be.Z)
		if !IsMovingPistonBlock(cur) {
			if mpState := MovingPistonBlockState(be.Facing, isSticky); mpState != StateAir {
				c.SetBlock(be.X, be.Y, be.Z, mpState)
			}
		}
	}
	pos := BlockPos{X: be.X, Y: be.Y, Z: be.Z}
	tr := c.pistonTracker()
	tr.mu.Lock()
	if tr.movingBlocks == nil {
		tr.movingBlocks = make(map[BlockPos]PistonMovingBlockEntity)
	}
	tr.movingBlocks[pos] = be
	tr.mu.Unlock()

	c.AddChunkStructureBlockEntity(StructureBlockEntity{
		ID: PistonBlockEntityID,
		X:  be.X,
		Y:  be.Y,
		Z:  be.Z,
	})
	cx, cz := int32(be.X>>4), int32(be.Z>>4)
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	if ch != nil {
		upsertRawBlockEntityOnChunk(ch, be.ToNBT(), be.X, be.Y, be.Z)
		c.markDirty(cx, cz)
	}
}

// GetPistonMovingBlockEntityAt returns the `PistonMovingBlockEntity` at (x, y, z), if any.
func (c *Cache) GetPistonMovingBlockEntityAt(x, y, z int) (PistonMovingBlockEntity, bool) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return PistonMovingBlockEntity{}, false
	}
	tr := c.pistonTracker()
	tr.mu.Lock()
	be, ok := tr.movingBlocks[BlockPos{X: x, Y: y, Z: z}]
	tr.mu.Unlock()
	return be, ok
}

// RemovePistonMovingBlockEntityAt removes the `PistonMovingBlockEntity` at (x, y, z).
func (c *Cache) RemovePistonMovingBlockEntityAt(x, y, z int) bool {
	if c == nil {
		return false
	}
	pos := BlockPos{X: x, Y: y, Z: z}
	tr := c.pistonTracker()
	tr.mu.Lock()
	_, existed := tr.movingBlocks[pos]
	delete(tr.movingBlocks, pos)
	tr.mu.Unlock()

	cx, cz := int32(x>>4), int32(z>>4)
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	if ch != nil {
		if sbe, ok := ch.StructureBlockEntityAt(x, y, z); ok && sbe.ID == PistonBlockEntityID {
			ch.RemoveStructureBlockEntity(x, y, z)
		}
		removePistonRawBlockEntityFromChunk(ch, x, y, z)
		c.markDirty(cx, cz)
	}
	return existed
}

// stepAllMovingPistons advances all active `PistonMovingBlockEntity` instances
// on `c` by one tick during `TickBlockUpdates()`:
//   - Tick 1: `Progress` advances `0.0 -> 0.5` and colliding / honey-stuck entities are pushed.
//   - Tick 2: `Progress` advances `0.5 -> 1.0`, finalizes all completed `moving_piston`
//     cells in two phases (placing final states first, then running survival/shape,
//     scheduled tick, observer, and redstone updates), and removes their block entities.
func (c *Cache) stepAllMovingPistons(now uint64, res *BlockUpdateResult) {
	if c == nil {
		return
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return
	}
	tr := v.(*pistonRuntimeTracker)
	tr.mu.Lock()
	if len(tr.movingBlocks) == 0 {
		tr.mu.Unlock()
		return
	}
	snapshot := make([]PistonMovingBlockEntity, 0, len(tr.movingBlocks))
	for _, be := range tr.movingBlocks {
		snapshot = append(snapshot, be)
	}
	tr.mu.Unlock()

	// Sort lower Y first so supporting blocks finalize before blocks resting on top of them.
	sort.Slice(snapshot, func(i, j int) bool {
		if snapshot[i].Y != snapshot[j].Y {
			return snapshot[i].Y < snapshot[j].Y
		}
		if snapshot[i].Z != snapshot[j].Z {
			return snapshot[i].Z < snapshot[j].Z
		}
		return snapshot[i].X < snapshot[j].X
	})

	type entityMoveNotice struct {
		pos        BlockPos
		dir        string
		extending  bool
		movedState uint16
	}
	type finalizedCell struct {
		pos        BlockPos
		oldMPState uint16
		finalState uint16
		movedState uint16
	}

	var entityNotices []entityMoveNotice
	var toFinalize []PistonMovingBlockEntity

	tr.mu.Lock()
	for _, item := range snapshot {
		pos := BlockPos{X: item.X, Y: item.Y, Z: item.Z}
		be, stillPresent := tr.movingBlocks[pos]
		if !stillPresent {
			continue
		}
		if be.createdInTick != 0 && be.createdInTick == now {
			continue
		}
		if be.Progress < 0.5 {
			be.ProgressO = be.Progress
			be.Progress = 0.5
			be.LastTicked = now
			tr.movingBlocks[pos] = be
			entityNotices = append(entityNotices, entityMoveNotice{
				pos:        pos,
				dir:        be.MovementDirection(),
				extending:  be.Extending,
				movedState: be.MovedState,
			})
		} else {
			toFinalize = append(toFinalize, be)
			entityNotices = append(entityNotices, entityMoveNotice{
				pos:        pos,
				dir:        be.MovementDirection(),
				extending:  be.Extending,
				movedState: be.MovedState,
			})
		}
	}
	tr.mu.Unlock()

	// Sync chunk rawBlockEntities & dirty flag for midpoint (0.5) updates.
	for _, n := range entityNotices {
		if be, ok := c.GetPistonMovingBlockEntityAt(n.pos.X, n.pos.Y, n.pos.Z); ok && be.Progress < 1.0 {
			cx, cz := int32(be.X>>4), int32(be.Z>>4)
			c.mu.Lock()
			ch := c.chunks[[2]int32{cx, cz}]
			c.mu.Unlock()
			if ch != nil {
				upsertRawBlockEntityOnChunk(ch, be.ToNBT(), be.X, be.Y, be.Z)
				c.markDirty(cx, cz)
			}
		}
		c.notifyPistonMoveEntities(n.pos, n.dir, n.extending, []BlockPos{n.pos}, []uint16{n.movedState})
	}

	if len(toFinalize) == 0 {
		return
	}

	// Phase A: Remove finalizing PistonMovingBlockEntities and place all FinalBlockStates.
	var finalized []finalizedCell
	for _, be := range toFinalize {
		if _, stillThere := c.GetPistonMovingBlockEntityAt(be.X, be.Y, be.Z); !stillThere {
			continue
		}
		c.RemovePistonMovingBlockEntityAt(be.X, be.Y, be.Z)
		curState := c.GetBlock(be.X, be.Y, be.Z)
		if !IsMovingPistonBlock(curState) {
			continue
		}
		finalState := be.FinalBlockState()
		if c.setBlockRecorded(be.X, be.Y, be.Z, finalState, res) {
			finalized = append(finalized, finalizedCell{
				pos:        BlockPos{X: be.X, Y: be.Y, Z: be.Z},
				oldMPState: curState,
				finalState: finalState,
				movedState: be.MovedState,
			})
		}
	}

	// Phase B: Survival/shape updates (`Block.updateFromNeighbourShapes` / `updateOrDestroy`),
	// scheduled fluid/falling ticks, observer notifications, and redstone propagation.
	for _, fc := range finalized {
		x, y, z := fc.pos.X, fc.pos.Y, fc.pos.Z
		cur := c.GetBlock(x, y, z)
		if cur == fc.finalState && !isAirState(cur) {
			if updated, stays := c.evaluateBlockSurvival(x, y, z, cur); !stays {
				c.notifyOrRecordPistonDestroyDrops(fc.pos, cur, res)
				c.setBlockRecorded(x, y, z, updated, res)
				cur = updated
			} else if updated != cur {
				c.setBlockRecorded(x, y, z, updated, res)
				cur = updated
			}
		}
		c.runNeighborSupportPass(x, y, z, res)
		c.scheduleAround(x, y, z)
		c.notifyObserversOfChangeAt(x, y, z, fc.oldMPState, cur)
		c.propagateRedstoneAround(x, y, z, fc.oldMPState, cur, res)
		if isBlockNamed(cur, "minecraft:observer") {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ObserverTickDelay)
		} else if info, ok := stateByID(cur); ok &&
			(info.Name == "minecraft:piston" || info.Name == "minecraft:sticky_piston") &&
			info.Properties["extended"] == "false" {
			// PistonBaseBlock.onPlace: a piston finishing retraction or pushed into
			// place immediately checks if it is powered and extends if able.
			pChanged := c.evaluatePistonRedstone(x, y, z, cur, info, res)
			for _, p := range pChanged {
				st := c.GetBlock(p.X, p.Y, p.Z)
				c.propagateRedstoneAround(p.X, p.Y, p.Z, st, st, res)
			}
		}
	}
}

// StepPistonMovingBlockEntityAt advances the `PistonMovingBlockEntity` at
// (x, y, z) by 1 game tick, matching vanilla PistonMovingBlockEntity.tick:
//   - Copies `ProgressO = Progress`.
//   - If `ProgressO >= 1.0`, removes the block entity and replaces
//     `minecraft:moving_piston` with `FinalBlockState()` (or `StateAir`),
//     propagating neighbor, observer, and redstone updates.
//   - Otherwise increments `Progress` by `0.5` (clamped to `1.0`) and translates
//     colliding entities along `MovementDirection()`.
func (c *Cache) StepPistonMovingBlockEntityAt(x, y, z int) (finalized bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	pos := BlockPos{X: x, Y: y, Z: z}
	tr := c.pistonTracker()
	tr.mu.Lock()
	be, ok := tr.movingBlocks[pos]
	if !ok {
		tr.mu.Unlock()
		return false, res
	}
	be.LastTicked = c.CurrentBlockTick()
	be.ProgressO = be.Progress
	if be.ProgressO >= 1.0 {
		delete(tr.movingBlocks, pos)
		tr.mu.Unlock()
		c.RemovePistonMovingBlockEntityAt(x, y, z)

		curState := c.GetBlock(x, y, z)
		if IsMovingPistonBlock(curState) {
			if be.MovedState == StateAir {
				c.setBlockRecorded(x, y, z, StateAir, &res)
			} else {
				finalState := be.FinalBlockState()
				if c.setBlockRecorded(x, y, z, finalState, &res) {
					c.runNeighborSupportPass(x, y, z, &res)
					c.scheduleAround(x, y, z)
					c.notifyObserversOfChangeAt(x, y, z, curState, finalState)
					c.propagateRedstoneAround(x, y, z, curState, finalState, &res)
					if isBlockNamed(finalState, "minecraft:observer") {
						c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ObserverTickDelay)
					}
				}
			}
		}
		return true, res
	}

	be.Progress += 0.5
	if be.Progress >= 1.0 {
		be.Progress = 1.0
	}
	tr.movingBlocks[pos] = be
	tr.mu.Unlock()

	cx, cz := int32(x>>4), int32(z>>4)
	c.mu.Lock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.Unlock()
	if ch != nil {
		upsertRawBlockEntityOnChunk(ch, be.ToNBT(), x, y, z)
		c.markDirty(cx, cz)
	}

	c.notifyPistonMoveEntities(pos, be.MovementDirection(), be.Extending, []BlockPos{pos}, []uint16{be.MovedState})
	return false, res
}

// FinalTickPistonMovingBlockEntityAt immediately finalizes a
// `PistonMovingBlockEntity` at (x, y, z) if `ProgressO < 1.0`, matching vanilla
// PistonMovingBlockEntity.finalTick().
func (c *Cache) FinalTickPistonMovingBlockEntityAt(x, y, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || y < c.minY() || y >= c.maxY() {
		return res
	}
	be, ok := c.GetPistonMovingBlockEntityAt(x, y, z)
	if !ok {
		return res
	}
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	if be.ProgressO < 1.0 {
		curState := c.GetBlock(x, y, z)
		if IsMovingPistonBlock(curState) {
			finalState := be.FinalBlockState()
			if c.setBlockRecorded(x, y, z, finalState, &res) {
				c.scheduleAround(x, y, z)
				c.notifyObserversOfChangeAt(x, y, z, curState, finalState)
				c.propagateRedstoneAround(x, y, z, curState, finalState, &res)
			}
		}
	}
	return res
}

// DestroyMovingPistonBlockAt breaks a `minecraft:moving_piston` at (x, y, z)
// and, matching vanilla MovingPistonBlock.destroy, also removes an adjacent
// extended `minecraft:piston` or `minecraft:sticky_piston` at
// `pos.relative(facing.getOpposite())`.
func (c *Cache) DestroyMovingPistonBlockAt(x, y, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil || y < c.minY() || y >= c.maxY() {
		return res
	}
	curState := c.GetBlock(x, y, z)
	info, ok := stateByID(curState)
	if !ok || info.Name != "minecraft:moving_piston" {
		return res
	}
	facing := info.Properties["facing"]
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	if c.setBlockRecorded(x, y, z, StateAir, &res) {
		c.scheduleAround(x, y, z)
	}
	if dx, dy, dz, ok := directionOffset3D(oppositeDirection(facing)); ok {
		bx, by, bz := x+dx, y+dy, z+dz
		if by >= c.minY() && by < c.maxY() {
			bState := c.GetBlock(bx, by, bz)
			if bInfo, ok := stateByID(bState); ok &&
				(bInfo.Name == "minecraft:piston" || bInfo.Name == "minecraft:sticky_piston") &&
				bInfo.Properties["extended"] == "true" {
				c.ClearPistonRuntimeAt(bx, by, bz)
				if c.setBlockRecorded(bx, by, bz, StateAir, &res) {
					c.scheduleAround(bx, by, bz)
					c.notifyObserversOfChangeAt(bx, by, bz, bState, StateAir)
					c.propagateRedstoneAround(bx, by, bz, bState, StateAir, &res)
				}
			}
		}
	}
	c.notifyObserversOfChangeAt(x, y, z, curState, StateAir)
	c.propagateRedstoneAround(x, y, z, curState, StateAir, &res)
	return res
}

// InteractMovingPistonBlockAt handles right-clicking a `minecraft:moving_piston`
// at (x, y, z), matching vanilla MovingPistonBlock.useWithoutItem:
// if there is no `PistonMovingBlockEntity` at (x, y, z), removes the orphan
// `moving_piston` block and returns (true, res); otherwise returns (false, empty).
func (c *Cache) InteractMovingPistonBlockAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	curState := c.GetBlock(x, y, z)
	if !IsMovingPistonBlock(curState) {
		return false, res
	}
	if _, hasBE := c.GetPistonMovingBlockEntityAt(x, y, z); !hasBE {
		_, res = c.ApplyBlockWithUpdates(x, y, z, StateAir)
		return true, res
	}
	return false, res
}

// MovingPistonMovedStateAt returns the underlying `MovedState` of a
// `PistonMovingBlockEntity` at (x, y, z) (used by MovingPistonBlock.getDrops
// and getCloneItemStack).
func (c *Cache) MovingPistonMovedStateAt(x, y, z int) (uint16, bool) {
	be, ok := c.GetPistonMovingBlockEntityAt(x, y, z)
	if !ok || be.MovedState == StateAir {
		return StateAir, false
	}
	return be.MovedState, true
}
