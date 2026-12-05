package world

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
)

// --- MovingPistonBlock (`minecraft:moving_piston`) & PistonMovingBlockEntity (`id: "minecraft:piston"`) ---

// PistonBlockEntityID is the block entity type ID for `minecraft:moving_piston`
// in vanilla 26.1.2 (`BlockEntityType.PISTON` = `"minecraft:piston"`).
const PistonBlockEntityID = "minecraft:piston"

var (
	nbtTagPistonBEID  nbt.Tag = nbt.String(PistonBlockEntityID)
	nbtTagByteZero    nbt.Tag = nbt.Byte(0)
	nbtTagByteOne     nbt.Tag = nbt.Byte(1)
	nbtTagFloatZero   nbt.Tag = nbt.Float(0)
	nbtTagFloatHalf   nbt.Tag = nbt.Float(0.5)
	nbtTagFloatOne    nbt.Tag = nbt.Float(1.0)
	nbtTagFacingDir3D         = [6]nbt.Tag{
		nbt.Int(0), nbt.Int(1), nbt.Int(2), nbt.Int(3), nbt.Int(4), nbt.Int(5),
	}
	pistonBlockStateNBTCache [65536]atomic.Pointer[nbt.Compound]
)

func nbtFloatTag(v float32) nbt.Tag {
	switch v {
	case 0:
		return nbtTagFloatZero
	case 0.5:
		return nbtTagFloatHalf
	case 1.0:
		return nbtTagFloatOne
	default:
		return nbt.Float(v)
	}
}

func cachedBlockStateNBT(state uint16) *nbt.Compound {
	if comp := pistonBlockStateNBTCache[state].Load(); comp != nil {
		return comp
	}
	stateComp := nbt.NewCompound()
	if info, ok := stateByID(state); ok && info.Name != "" {
		stateComp.Set("Name", nbt.String(info.Name))
		if len(info.Properties) > 0 {
			propsComp := nbt.NewCompound()
			keys := make([]string, 0, len(info.Properties))
			for k := range info.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				propsComp.Set(k, nbt.String(info.Properties[k]))
			}
			stateComp.Set("Properties", propsComp)
		}
	} else {
		stateComp.Set("Name", nbt.String("minecraft:air"))
	}
	pistonBlockStateNBTCache[state].Store(stateComp)
	return stateComp
}

func pistonMovingBEToNBTFast(be PistonMovingBlockEntity) *nbt.Compound {
	extTag := nbtTagByteZero
	if be.Extending {
		extTag = nbtTagByteOne
	}
	srcTag := nbtTagByteZero
	if be.IsSourcePiston {
		srcTag = nbtTagByteOne
	}
	savedProgress := be.ProgressO
	if savedProgress == 0 && be.Progress > 0 {
		savedProgress = be.Progress
	}
	dirIdx := pistonDirFromNameNormalized(be.Facing)
	if dirIdx >= 6 {
		dirIdx = pDirDown
	}
	return nbt.NewCompound().
		Set("id", nbtTagPistonBEID).
		Set("x", nbt.Int(int32(be.X))).
		Set("y", nbt.Int(int32(be.Y))).
		Set("z", nbt.Int(int32(be.Z))).
		Set("blockState", cachedBlockStateNBT(be.MovedState)).
		Set("facing", nbtTagFacingDir3D[dirIdx]).
		Set("progress", nbtFloatTag(savedProgress)).
		Set("extending", extTag).
		Set("source", srcTag)
}

// IsMovingPistonBlock reports whether state is `minecraft:moving_piston`.
func IsMovingPistonBlock(state uint16) bool {
	ensurePistonTables()
	return pistonBlockFlags[state]&pfMovingPiston != 0
}

// MovingPistonBlockState returns the block state ID for
// `minecraft:moving_piston[facing=...,type=normal|sticky]`.
func MovingPistonBlockState(facing string, isSticky bool) uint16 {
	ensurePistonTables()
	dirIdx := pistonDirFromNameNormalized(facing)
	if dirIdx >= 6 {
		dirIdx = pDirNorth
	}
	stickyIdx := 0
	if isSticky {
		stickyIdx = 1
	}
	return movingPistonStates[dirIdx][stickyIdx]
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
	var normFacing string
	if d := pistonDirFromName(facing); d < 6 {
		normFacing = pistonDirNames[d]
	} else {
		normFacing = strings.ToLower(strings.TrimSpace(facing))
		if normFacing == "" {
			normFacing = "north"
		}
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
	if d := pistonDirFromName(be.Facing); d < 6 {
		return pistonDirNames[d^1]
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
	ensurePistonTables()
	if !be.IsSourcePiston {
		return pistonNonSourceFinal[be.MovedState]
	}
	f := pistonBlockFlags[be.MovedState]
	if !be.Extending {
		if f&pfPistonBase != 0 {
			dirIdx := pistonStateFacing[be.MovedState]
			if dirIdx < 6 {
				stickyIdx := 0
				if f&pfPistonSticky != 0 {
					stickyIdx = 1
				}
				if retracted := pistonBaseStates[dirIdx][stickyIdx][0]; retracted != 0 {
					return retracted
				}
			}
			return be.MovedState
		}
		return StateAir
	}
	dirIdx := pistonDirFromName(be.Facing)
	if dirIdx < 6 {
		stickyIdx := 0
		if f&pfPistonSticky != 0 {
			stickyIdx = 1
		}
		if st := pistonHeadStates[dirIdx][stickyIdx]; st != 0 {
			return st
		}
	}
	return be.MovedState
}

// ActiveMovingPistonCount returns the number of active `PistonMovingBlockEntity`
// instances currently tracked on c.
func (c *Cache) ActiveMovingPistonCount() int {
	if c == nil || globalActiveMovingPistons.Load() == 0 {
		return 0
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return 0
	}
	tr := v.(*pistonRuntimeTracker)
	if tr.movingHint.Load() == 0 {
		return 0
	}
	tr.mu.Lock()
	tr.syncMovingCountLocked()
	n := len(tr.movingBlocks)
	tr.mu.Unlock()
	return n
}

func (c *Cache) activeMovingPistonChunks() [][2]int32 {
	if c == nil || globalActiveMovingPistons.Load() == 0 {
		return nil
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return nil
	}
	tr := v.(*pistonRuntimeTracker)
	if tr.movingHint.Load() == 0 {
		return nil
	}
	tr.mu.Lock()
	tr.syncMovingCountLocked()
	if len(tr.movingBlocks) == 0 {
		tr.mu.Unlock()
		return nil
	}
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

func upsertRawBlockEntityOnChunkOwnedLocked(ch *Chunk, comp *nbt.Compound, x, y, z int) {
	for i, existing := range ch.rawBlockEntities {
		if existing != nil &&
			int(nbtAsInt(existing, "x")) == x &&
			int(nbtAsInt(existing, "y")) == y &&
			int(nbtAsInt(existing, "z")) == z {
			ch.rawBlockEntities[i] = comp
			return
		}
	}
	ch.rawBlockEntities = append(ch.rawBlockEntities, comp)
}

func upsertStructBlockEntityLocked(ch *Chunk, sbe StructureBlockEntity) {
	for i := range ch.blockEntities {
		if ch.blockEntities[i].X == sbe.X && ch.blockEntities[i].Y == sbe.Y && ch.blockEntities[i].Z == sbe.Z {
			ch.blockEntities[i] = sbe
			return
		}
	}
	ch.blockEntities = append(ch.blockEntities, sbe)
}

func updatePistonProgressOnChunk(ch *Chunk, be PistonMovingBlockEntity) {
	if ch == nil {
		return
	}
	savedProgress := be.ProgressO
	if savedProgress == 0 && be.Progress > 0 {
		savedProgress = be.Progress
	}
	progTag := nbtFloatTag(savedProgress)
	ch.mu.Lock()
	for _, existing := range ch.rawBlockEntities {
		if existing != nil &&
			int(nbtAsInt(existing, "x")) == be.X &&
			int(nbtAsInt(existing, "y")) == be.Y &&
			int(nbtAsInt(existing, "z")) == be.Z {
			existing.Set("progress", progTag)
			ch.mu.Unlock()
			return
		}
	}
	ch.rawBlockEntities = append(ch.rawBlockEntities, pistonMovingBEToNBTFast(be))
	ch.mu.Unlock()
}

func removePistonChunkBEsLocked(ch *Chunk, x, y, z int) {
	for i := range ch.blockEntities {
		if ch.blockEntities[i].X == x && ch.blockEntities[i].Y == y && ch.blockEntities[i].Z == z {
			if ch.blockEntities[i].ID == PistonBlockEntityID {
				ch.blockEntities = append(ch.blockEntities[:i], ch.blockEntities[i+1:]...)
			}
			break
		}
	}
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

func removePistonChunkBEsBatch(ch *Chunk, positions []BlockPos) {
	if ch == nil || len(positions) == 0 {
		return
	}
	ch.mu.Lock()
	if len(ch.blockEntities) > 0 {
		dstStruct := ch.blockEntities[:0]
		for _, sbe := range ch.blockEntities {
			if sbe.ID == PistonBlockEntityID {
				matched := false
				for _, p := range positions {
					if sbe.X == p.X && sbe.Y == p.Y && sbe.Z == p.Z {
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
			dstStruct = append(dstStruct, sbe)
		}
		ch.blockEntities = dstStruct
	}
	if len(ch.rawBlockEntities) > 0 {
		dstRaw := ch.rawBlockEntities[:0]
		for _, existing := range ch.rawBlockEntities {
			if existing == nil {
				continue
			}
			if idTag, ok := existing.Get("id"); ok {
				if idStr, ok := idTag.(nbt.String); ok && (string(idStr) == PistonBlockEntityID || string(idStr) == "piston") {
					ex := int(nbtAsInt(existing, "x"))
					ey := int(nbtAsInt(existing, "y"))
					ez := int(nbtAsInt(existing, "z"))
					matched := false
					for _, p := range positions {
						if ex == p.X && ey == p.Y && ez == p.Z {
							matched = true
							break
						}
					}
					if matched {
						continue
					}
				}
			}
			dstRaw = append(dstRaw, existing)
		}
		ch.rawBlockEntities = dstRaw
	}
	ch.mu.Unlock()
}

// SetPistonMovingBlockEntity places a `minecraft:moving_piston` block at
// (be.X, be.Y, be.Z) (if not already present) and registers its
// `PistonMovingBlockEntity` (`id: "minecraft:piston"`) in runtime storage and
// on the chunk's block_entities.
func (c *Cache) SetPistonMovingBlockEntity(be PistonMovingBlockEntity) {
	c.setPistonMovingBlockEntityInternal(be, true)
}

func (c *Cache) setPistonMovingBlockEntityInternal(be PistonMovingBlockEntity, ensureBlock bool) {
	if c == nil {
		return
	}
	minY, maxY := c.yBounds()
	if be.Y < minY || be.Y >= maxY {
		return
	}
	ensurePistonTables()
	if d := pistonDirFromName(be.Facing); d < 6 {
		be.Facing = pistonDirNames[d]
	} else if be.Facing == "" {
		be.Facing = "north"
	} else {
		be.Facing = strings.ToLower(strings.TrimSpace(be.Facing))
	}
	if ensureBlock {
		isSticky := pistonBlockFlags[be.MovedState]&pfPistonSticky != 0
		cur := c.GetBlock(be.X, be.Y, be.Z)
		if pistonBlockFlags[cur]&pfMovingPiston == 0 {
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
	tr.syncMovingCountLocked()
	tr.mu.Unlock()

	cx, cz := int32(be.X>>4), int32(be.Z>>4)
	key := [2]int32{cx, cz}
	c.mu.RLock()
	ch := c.chunks[key]
	c.mu.RUnlock()
	if ch == nil {
		c.startUse(key)
		loaded, err := c.chunkAtErr(cx, cz)
		c.endUse(key)
		if err == nil {
			ch = loaded
		}
	}
	if ch != nil {
		comp := pistonMovingBEToNBTFast(be)
		ch.mu.Lock()
		upsertStructBlockEntityLocked(ch, StructureBlockEntity{
			ID: PistonBlockEntityID,
			X:  be.X,
			Y:  be.Y,
			Z:  be.Z,
		})
		upsertRawBlockEntityOnChunkOwnedLocked(ch, comp, be.X, be.Y, be.Z)
		ch.mu.Unlock()
		c.markDirty(cx, cz)
	}
}

func (c *Cache) setPistonMovingBlockEntitiesBatch(bes []PistonMovingBlockEntity) {
	if c == nil || len(bes) == 0 {
		return
	}
	ensurePistonTables()
	minY, maxY := c.yBounds()
	tr := c.pistonTracker()
	tr.mu.Lock()
	if tr.movingBlocks == nil {
		tr.movingBlocks = make(map[BlockPos]PistonMovingBlockEntity, len(bes))
	}
	for i := range bes {
		be := &bes[i]
		if be.Y < minY || be.Y >= maxY {
			continue
		}
		tr.movingBlocks[BlockPos{X: be.X, Y: be.Y, Z: be.Z}] = *be
	}
	tr.syncMovingCountLocked()
	tr.mu.Unlock()

	// Group by chunk so we acquire c.mu / ch.mu once per chunk.
	type chunkBEGroup struct {
		key  [2]int32
		ch   *Chunk
		idxs [16]int
		more []int
		n    int
	}
	var groupsBuf [4]chunkBEGroup
	groups := groupsBuf[:0]
	for i := range bes {
		be := &bes[i]
		if be.Y < minY || be.Y >= maxY {
			continue
		}
		key := [2]int32{int32(be.X >> 4), int32(be.Z >> 4)}
		gi := -1
		for j := range groups {
			if groups[j].key == key {
				gi = j
				break
			}
		}
		if gi < 0 {
			groups = append(groups, chunkBEGroup{key: key})
			gi = len(groups) - 1
		}
		g := &groups[gi]
		if g.n < len(g.idxs) {
			g.idxs[g.n] = i
		} else {
			g.more = append(g.more, i)
		}
		g.n++
	}

	c.mu.RLock()
	for gi := range groups {
		groups[gi].ch = c.chunks[groups[gi].key]
	}
	c.mu.RUnlock()

	for gi := range groups {
		g := &groups[gi]
		if g.ch == nil {
			c.startUse(g.key)
			loaded, err := c.chunkAtErr(g.key[0], g.key[1])
			c.endUse(g.key)
			if err != nil || loaded == nil {
				continue
			}
			g.ch = loaded
		}
		g.ch.mu.Lock()
		for k := 0; k < g.n; k++ {
			var idx int
			if k < len(g.idxs) {
				idx = g.idxs[k]
			} else {
				idx = g.more[k-len(g.idxs)]
			}
			be := bes[idx]
			upsertStructBlockEntityLocked(g.ch, StructureBlockEntity{
				ID: PistonBlockEntityID,
				X:  be.X,
				Y:  be.Y,
				Z:  be.Z,
			})
			upsertRawBlockEntityOnChunkOwnedLocked(g.ch, pistonMovingBEToNBTFast(be), be.X, be.Y, be.Z)
		}
		g.ch.mu.Unlock()
		c.markDirty(g.key[0], g.key[1])
	}
}

// GetPistonMovingBlockEntityAt returns the `PistonMovingBlockEntity` at (x, y, z), if any.
func (c *Cache) GetPistonMovingBlockEntityAt(x, y, z int) (PistonMovingBlockEntity, bool) {
	if c == nil || globalActiveMovingPistons.Load() == 0 {
		return PistonMovingBlockEntity{}, false
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return PistonMovingBlockEntity{}, false
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return PistonMovingBlockEntity{}, false
	}
	tr := v.(*pistonRuntimeTracker)
	if tr.movingHint.Load() == 0 {
		return PistonMovingBlockEntity{}, false
	}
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
	var existed bool
	if v, ok := pistonTrackers.Load(c); ok && v != nil {
		tr := v.(*pistonRuntimeTracker)
		pos := BlockPos{X: x, Y: y, Z: z}
		tr.mu.Lock()
		_, existed = tr.movingBlocks[pos]
		if existed {
			delete(tr.movingBlocks, pos)
			tr.syncMovingCountLocked()
		}
		tr.mu.Unlock()
	}

	cx, cz := int32(x>>4), int32(z>>4)
	c.mu.RLock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.RUnlock()
	if ch != nil {
		ch.mu.Lock()
		removePistonChunkBEsLocked(ch, x, y, z)
		ch.mu.Unlock()
		c.markDirty(cx, cz)
	}
	return existed
}

type pistonEntityMoveNotice struct {
	pos        BlockPos
	dir        string
	extending  bool
	movedState uint16
}

type pistonFinalizedCell struct {
	pos        BlockPos
	oldMPState uint16
	finalState uint16
	movedState uint16
}

type movingPistonTickScratch struct {
	snapshot      []PistonMovingBlockEntity
	midpoints     []PistonMovingBlockEntity
	entityNotices []pistonEntityMoveNotice
	toFinalize    []PistonMovingBlockEntity
	removed       []PistonMovingBlockEntity
	edits         []pistonBlockEdit
	editBEIdx     []int
	finalized     []pistonFinalizedCell
}

var movingPistonTickScratchPool = sync.Pool{
	New: func() any {
		return &movingPistonTickScratch{
			snapshot:      make([]PistonMovingBlockEntity, 0, 32),
			midpoints:     make([]PistonMovingBlockEntity, 0, 32),
			entityNotices: make([]pistonEntityMoveNotice, 0, 32),
			toFinalize:    make([]PistonMovingBlockEntity, 0, 32),
			removed:       make([]PistonMovingBlockEntity, 0, 32),
			edits:         make([]pistonBlockEdit, 0, 32),
			editBEIdx:     make([]int, 0, 32),
			finalized:     make([]pistonFinalizedCell, 0, 32),
		}
	},
}

func (c *Cache) hasAdjacentObserver(x, y, z int) bool {
	r := c.newLocalBlockReader()
	for _, off := range sixNeighborOffsets {
		ny := y + off[1]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		if pistonBlockFlags[r.get(x+off[0], ny, z+off[2])]&pfObserver != 0 {
			r.release()
			return true
		}
	}
	r.release()
	return false
}

// stepAllMovingPistons advances all active `PistonMovingBlockEntity` instances
// on `c` by one tick during `TickBlockUpdates()`:
//   - Tick 1: `Progress` advances `0.0 -> 0.5` and colliding / honey-stuck entities are pushed.
//   - Tick 2: `Progress` advances `0.5 -> 1.0`, finalizes all completed `moving_piston`
//     cells in two phases (placing final states first, then running survival/shape,
//     scheduled tick, observer, and redstone updates), and removes their block entities.
func (c *Cache) stepAllMovingPistons(now uint64, res *BlockUpdateResult) {
	if c == nil || globalActiveMovingPistons.Load() == 0 {
		return
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return
	}
	tr := v.(*pistonRuntimeTracker)
	if tr.movingHint.Load() == 0 {
		return
	}
	ensurePistonTables()

	sc := movingPistonTickScratchPool.Get().(*movingPistonTickScratch)
	sc.snapshot = sc.snapshot[:0]
	sc.midpoints = sc.midpoints[:0]
	sc.entityNotices = sc.entityNotices[:0]
	sc.toFinalize = sc.toFinalize[:0]
	sc.removed = sc.removed[:0]
	sc.edits = sc.edits[:0]
	sc.editBEIdx = sc.editBEIdx[:0]
	sc.finalized = sc.finalized[:0]
	defer func() {
		if cap(sc.snapshot) <= 512 {
			movingPistonTickScratchPool.Put(sc)
		}
	}()

	tr.mu.Lock()
	if len(tr.movingBlocks) == 0 {
		tr.syncMovingCountLocked()
		tr.mu.Unlock()
		return
	}
	for _, be := range tr.movingBlocks {
		sc.snapshot = append(sc.snapshot, be)
	}
	tr.mu.Unlock()

	// Sort lower Y first so supporting blocks finalize before blocks resting on top of them.
	if len(sc.snapshot) > 1 {
		slices.SortFunc(sc.snapshot, func(a, b PistonMovingBlockEntity) int {
			if a.Y != b.Y {
				if a.Y < b.Y {
					return -1
				}
				return 1
			}
			if a.Z != b.Z {
				if a.Z < b.Z {
					return -1
				}
				return 1
			}
			if a.X < b.X {
				return -1
			}
			if a.X > b.X {
				return 1
			}
			return 0
		})
	}

	moveListener := c.getPistonMoveEntitiesListener()

	tr.mu.Lock()
	for _, item := range sc.snapshot {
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
			sc.midpoints = append(sc.midpoints, be)
			if moveListener != nil {
				sc.entityNotices = append(sc.entityNotices, pistonEntityMoveNotice{
					pos:        pos,
					dir:        be.MovementDirection(),
					extending:  be.Extending,
					movedState: be.MovedState,
				})
			}
		} else {
			sc.toFinalize = append(sc.toFinalize, be)
			if moveListener != nil && be.LastTicked == 0 {
				sc.entityNotices = append(sc.entityNotices, pistonEntityMoveNotice{
					pos:        pos,
					dir:        be.MovementDirection(),
					extending:  be.Extending,
					movedState: be.MovedState,
				})
			}
		}
	}
	tr.mu.Unlock()

	// Sync chunk rawBlockEntities & dirty flag ONLY for midpoint (0.5) updates (in-place, zero NBT allocs).
	if len(sc.midpoints) > 0 {
		var cachedKey [2]int32
		var cachedCh *Chunk
		hasCached := false
		for _, be := range sc.midpoints {
			cx, cz := int32(be.X>>4), int32(be.Z>>4)
			key := [2]int32{cx, cz}
			var ch *Chunk
			if hasCached && key == cachedKey {
				ch = cachedCh
			} else {
				c.mu.RLock()
				ch = c.chunks[key]
				c.mu.RUnlock()
				cachedKey = key
				cachedCh = ch
				hasCached = true
			}
			if ch != nil {
				updatePistonProgressOnChunk(ch, be)
				c.markDirty(cx, cz)
			}
		}
	}

	if moveListener != nil && len(sc.entityNotices) > 0 {
		// Group notices by (dir, extending) so PushEntitiesWithPiston deduplicates
		// each entity across all simultaneously moving blocks in the same piston push.
		n := len(sc.entityNotices)
		if n == 1 {
			first := sc.entityNotices[0]
			var posArr [1]BlockPos
			var stArr [1]uint16
			posArr[0] = first.pos
			stArr[0] = first.movedState
			moveListener(first.pos, first.dir, first.extending, posArr[:], stArr[:])
		} else {
			var usedBuf [32]bool
			var used []bool
			if n <= len(usedBuf) {
				used = usedBuf[:n]
			} else {
				used = make([]bool, n)
			}
			var posBuf [32]BlockPos
			var stBuf [32]uint16
			for i := 0; i < n; i++ {
				if used[i] {
					continue
				}
				used[i] = true
				base := sc.entityNotices[i]
				positions := append(posBuf[:0], base.pos)
				states := append(stBuf[:0], base.movedState)
				for j := i + 1; j < n; j++ {
					if !used[j] && sc.entityNotices[j].dir == base.dir && sc.entityNotices[j].extending == base.extending {
						used[j] = true
						positions = append(positions, sc.entityNotices[j].pos)
						states = append(states, sc.entityNotices[j].movedState)
					}
				}
				moveListener(base.pos, base.dir, base.extending, positions, states)
			}
		}
	}

	if len(sc.toFinalize) == 0 {
		return
	}

	// Phase A: Remove finalizing PistonMovingBlockEntities in one tracker lock + one pass per chunk,
	// then place all FinalBlockStates with batched per-chunk light relaxation.
	tr.mu.Lock()
	for _, be := range sc.toFinalize {
		pos := BlockPos{X: be.X, Y: be.Y, Z: be.Z}
		if _, stillThere := tr.movingBlocks[pos]; !stillThere {
			continue
		}
		delete(tr.movingBlocks, pos)
		sc.removed = append(sc.removed, be)
	}
	tr.syncMovingCountLocked()
	tr.mu.Unlock()

	if len(sc.removed) == 0 {
		return
	}

	// Batch-remove chunk StructureBlockEntity + rawBlockEntities grouped by chunk.
	var remKeysBuf [8][2]int32
	remKeys := remKeysBuf[:0]
	for _, be := range sc.removed {
		key := [2]int32{int32(be.X >> 4), int32(be.Z >> 4)}
		found := false
		for _, k := range remKeys {
			if k == key {
				found = true
				break
			}
		}
		if !found {
			remKeys = append(remKeys, key)
		}
	}
	var posBuf [64]BlockPos
	for _, key := range remKeys {
		positions := posBuf[:0]
		for _, be := range sc.removed {
			if int32(be.X>>4) == key[0] && int32(be.Z>>4) == key[1] {
				positions = append(positions, BlockPos{X: be.X, Y: be.Y, Z: be.Z})
			}
		}
		c.mu.RLock()
		ch := c.chunks[key]
		c.mu.RUnlock()
		if ch != nil {
			removePistonChunkBEsBatch(ch, positions)
			c.markDirty(key[0], key[1])
		}
	}

	// Read current states using a single localBlockReader and build batched final block edits.
	lr := c.newLocalBlockReader()
	for i, be := range sc.removed {
		curState := lr.get(be.X, be.Y, be.Z)
		if pistonBlockFlags[curState]&pfMovingPiston == 0 {
			continue
		}
		finalState := be.FinalBlockState()
		sc.edits = append(sc.edits, pistonBlockEdit{
			pos:      BlockPos{X: be.X, Y: be.Y, Z: be.Z},
			newState: finalState,
		})
		sc.editBEIdx = append(sc.editBEIdx, i)
	}
	lr.release()

	if len(sc.edits) == 0 {
		return
	}

	c.pistonSetBlocksRecordedBatch(sc.edits, res, nil)

	anyFinalizedObserver := false
	for i := range sc.edits {
		e := &sc.edits[i]
		if !e.applied {
			continue
		}
		if pistonBlockFlags[e.newState]&pfObserver != 0 {
			anyFinalizedObserver = true
		}
		sc.finalized = append(sc.finalized, pistonFinalizedCell{
			pos:        e.pos,
			oldMPState: e.oldState,
			finalState: e.newState,
			movedState: sc.removed[sc.editBEIdx[i]].MovedState,
		})
	}

	// Phase B: Survival/shape updates (`Block.updateFromNeighbourShapes` / `updateOrDestroy`),
	// scheduled fluid/falling ticks, observer notifications, and redstone propagation.
	for _, fc := range sc.finalized {
		x, y, z := fc.pos.X, fc.pos.Y, fc.pos.Z
		cur := c.GetBlock(x, y, z)
		if cur == fc.finalState && pistonBlockFlags[cur]&pfAir == 0 {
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
		if anyFinalizedObserver && c.hasAdjacentObserver(x, y, z) {
			c.notifyObserversOfChangeAt(x, y, z, fc.oldMPState, cur)
		}
		c.propagateRedstoneAround(x, y, z, fc.oldMPState, cur, res)
		cf := pistonBlockFlags[cur]
		if cf&pfObserver != 0 {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ObserverTickDelay)
		} else if cf&(pfPistonBase|pfPistonExtended) == pfPistonBase {
			// PistonBaseBlock.onPlace: a piston finishing retraction or pushed into
			// place immediately checks if it is powered and extends if able.
			pChanged := c.evaluatePistonRedstone(x, y, z, cur, stateByIDTable[cur], res)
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
	if c == nil || globalActiveMovingPistons.Load() == 0 {
		return false, res
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false, res
	}
	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return false, res
	}
	tr := v.(*pistonRuntimeTracker)
	if tr.movingHint.Load() == 0 {
		return false, res
	}
	ensurePistonTables()
	pos := BlockPos{X: x, Y: y, Z: z}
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
		tr.syncMovingCountLocked()
		tr.mu.Unlock()
		c.RemovePistonMovingBlockEntityAt(x, y, z)

		curState := c.GetBlock(x, y, z)
		if pistonBlockFlags[curState]&pfMovingPiston != 0 {
			if be.MovedState == StateAir {
				c.setBlockRecorded(x, y, z, StateAir, &res)
			} else {
				finalState := be.FinalBlockState()
				if c.setBlockRecorded(x, y, z, finalState, &res) {
					c.runNeighborSupportPass(x, y, z, &res)
					c.scheduleAround(x, y, z)
					c.propagateRedstoneAround(x, y, z, curState, finalState, &res)
					if pistonBlockFlags[finalState]&pfObserver != 0 {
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
	c.mu.RLock()
	ch := c.chunks[[2]int32{cx, cz}]
	c.mu.RUnlock()
	if ch != nil {
		updatePistonProgressOnChunk(ch, be)
		c.markDirty(cx, cz)
	}

	if fn := c.getPistonMoveEntitiesListener(); fn != nil {
		fn(pos, be.MovementDirection(), be.Extending, []BlockPos{pos}, []uint16{be.MovedState})
	}
	return false, res
}

// FinalTickPistonMovingBlockEntityAt immediately finalizes a
// `PistonMovingBlockEntity` at (x, y, z) if `ProgressO < 1.0`, matching vanilla
// PistonMovingBlockEntity.finalTick().
func (c *Cache) FinalTickPistonMovingBlockEntityAt(x, y, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if c == nil {
		return res
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return res
	}
	be, ok := c.GetPistonMovingBlockEntityAt(x, y, z)
	if !ok {
		return res
	}
	ensurePistonTables()
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	if be.ProgressO < 1.0 {
		curState := c.GetBlock(x, y, z)
		if pistonBlockFlags[curState]&pfMovingPiston != 0 {
			finalState := be.FinalBlockState()
			if c.setBlockRecorded(x, y, z, finalState, &res) {
				c.scheduleAround(x, y, z)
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
	if c == nil {
		return res
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return res
	}
	ensurePistonTables()
	curState := c.GetBlock(x, y, z)
	if pistonBlockFlags[curState]&pfMovingPiston == 0 {
		return res
	}
	dirIdx := pistonStateFacing[curState]
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	if c.setBlockRecorded(x, y, z, StateAir, &res) {
		c.scheduleAround(x, y, z)
	}
	if dirIdx < 6 {
		oppOff := pistonDirOffsets[dirIdx^1]
		bx, by, bz := x+oppOff[0], y+oppOff[1], z+oppOff[2]
		if by >= minY && by < maxY {
			bState := c.GetBlock(bx, by, bz)
			if pistonBlockFlags[bState]&(pfPistonBase|pfPistonExtended) == (pfPistonBase | pfPistonExtended) {
				c.ClearPistonRuntimeAt(bx, by, bz)
				if c.setBlockRecorded(bx, by, bz, StateAir, &res) {
					c.scheduleAround(bx, by, bz)
					c.propagateRedstoneAround(bx, by, bz, bState, StateAir, &res)
				}
			}
		}
	}
	c.propagateRedstoneAround(x, y, z, curState, StateAir, &res)
	return res
}

// InteractMovingPistonBlockAt handles right-clicking a `minecraft:moving_piston`
// at (x, y, z), matching vanilla MovingPistonBlock.useWithoutItem:
// if there is no `PistonMovingBlockEntity` at (x, y, z), removes the orphan
// `moving_piston` block and returns (true, res); otherwise returns (false, empty).
func (c *Cache) InteractMovingPistonBlockAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	if c == nil {
		return false, res
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false, res
	}
	if !IsMovingPistonBlock(c.GetBlock(x, y, z)) {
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
