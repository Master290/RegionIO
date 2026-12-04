package world

import (
	"sort"
	"strings"

	"regionio/internal/nbt"
)

// --- Piston Runtime State Persistence & Chunk Unload/Reload ---

// PistonRuntimeEntrySnapshot captures the runtime state of a piston at (X, Y, Z).
type PistonRuntimeEntrySnapshot struct {
	X, Y, Z           int
	PulseStartTick    uint64
	LastExtendedTick  uint64
	PushedOnThisPulse bool
	PendingAction     uint8 // 0=none, 1=extend, 2=retract
	SpitOnRetract     bool
}

func sortPistonSnapshots(entries []PistonRuntimeEntrySnapshot) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Y != entries[j].Y {
			return entries[i].Y < entries[j].Y
		}
		if entries[i].Z != entries[j].Z {
			return entries[i].Z < entries[j].Z
		}
		return entries[i].X < entries[j].X
	})
}

// ExportPistonRuntimeEntries returns a deterministic snapshot of all non-idle
// piston runtime tracker entries on c.
func (c *Cache) ExportPistonRuntimeEntries() []PistonRuntimeEntrySnapshot {
	if c == nil {
		return nil
	}
	tr := c.pistonTracker()
	tr.mu.Lock()
	var out []PistonRuntimeEntrySnapshot
	for pos, e := range tr.entries {
		if e == nil {
			continue
		}
		if e.pendingAction == pistonActionNone && !e.pushedOnThisPulse && !e.spitOnRetract &&
			e.pulseStartTick == 0 && e.lastExtendedTick == 0 {
			continue
		}
		out = append(out, PistonRuntimeEntrySnapshot{
			X:                 pos.X,
			Y:                 pos.Y,
			Z:                 pos.Z,
			PulseStartTick:    e.pulseStartTick,
			LastExtendedTick:  e.lastExtendedTick,
			PushedOnThisPulse: e.pushedOnThisPulse,
			PendingAction:     uint8(e.pendingAction),
			SpitOnRetract:     e.spitOnRetract,
		})
	}
	tr.mu.Unlock()
	sortPistonSnapshots(out)
	return out
}

// ImportPistonRuntimeEntries restores piston runtime tracker entries onto c.
func (c *Cache) ImportPistonRuntimeEntries(entries []PistonRuntimeEntrySnapshot) int {
	if c == nil || len(entries) == 0 {
		return 0
	}
	tr := c.pistonTracker()
	tr.mu.Lock()
	var toSchedule []BlockPos
	imported := 0
	for _, snap := range entries {
		if snap.Y < c.minY() || snap.Y >= c.maxY() {
			continue
		}
		pos := BlockPos{X: snap.X, Y: snap.Y, Z: snap.Z}
		act := pistonActionKind(snap.PendingAction)
		if act > pistonActionRetract {
			act = pistonActionNone
		}
		tr.entries[pos] = &pistonStateEntry{
			pulseStartTick:    snap.PulseStartTick,
			lastExtendedTick:  snap.LastExtendedTick,
			pushedOnThisPulse: snap.PushedOnThisPulse,
			pendingAction:     act,
			spitOnRetract:     snap.SpitOnRetract,
		}
		if act != pistonActionNone {
			toSchedule = append(toSchedule, pos)
		}
		imported++
	}
	tr.mu.Unlock()

	for _, pos := range toSchedule {
		if !c.HasPendingBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone) {
			c.ScheduleBlockUpdate(pos.X, pos.Y, pos.Z, UpdateRedstone, PistonTickDelay)
		}
	}
	return imported
}

// UnloadChunkPistonRuntime extracts and removes all piston runtime tracker
// entries belonging to chunk (cx, cz).
func (c *Cache) UnloadChunkPistonRuntime(cx, cz int32) []PistonRuntimeEntrySnapshot {
	if c == nil {
		return nil
	}
	tr := c.pistonTracker()
	tr.mu.Lock()
	var out []PistonRuntimeEntrySnapshot
	for pos, e := range tr.entries {
		if int32(pos.X>>4) != cx || int32(pos.Z>>4) != cz {
			continue
		}
		if e != nil && (e.pendingAction != pistonActionNone || e.pushedOnThisPulse || e.spitOnRetract ||
			e.pulseStartTick > 0 || e.lastExtendedTick > 0) {
			out = append(out, PistonRuntimeEntrySnapshot{
				X:                 pos.X,
				Y:                 pos.Y,
				Z:                 pos.Z,
				PulseStartTick:    e.pulseStartTick,
				LastExtendedTick:  e.lastExtendedTick,
				PushedOnThisPulse: e.pushedOnThisPulse,
				PendingAction:     uint8(e.pendingAction),
				SpitOnRetract:     e.spitOnRetract,
			})
		}
		delete(tr.entries, pos)
	}
	tr.mu.Unlock()
	sortPistonSnapshots(out)
	return out
}

// EncodePistonRuntimeNBT encodes a slice of PistonRuntimeEntrySnapshot into an NBT list.
func EncodePistonRuntimeNBT(entries []PistonRuntimeEntrySnapshot) nbt.List {
	if len(entries) == 0 {
		return nbt.List{ElemID: nbt.TagEnd}
	}
	elems := make([]nbt.Tag, 0, len(entries))
	for _, e := range entries {
		var pushedByte, spitByte int8
		if e.PushedOnThisPulse {
			pushedByte = 1
		}
		if e.SpitOnRetract {
			spitByte = 1
		}
		comp := nbt.NewCompound().
			Set("x", nbt.Int(int32(e.X))).
			Set("y", nbt.Int(int32(e.Y))).
			Set("z", nbt.Int(int32(e.Z))).
			Set("pulse_start_tick", nbt.Long(int64(e.PulseStartTick))).
			Set("last_extended_tick", nbt.Long(int64(e.LastExtendedTick))).
			Set("pushed_on_pulse", nbt.Byte(pushedByte)).
			Set("pending_action", nbt.Byte(int8(e.PendingAction))).
			Set("spit_on_retract", nbt.Byte(spitByte))
		elems = append(elems, comp)
	}
	return nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	}
}

// DecodePistonRuntimeNBT decodes a PistonRuntimeEntrySnapshot slice from an NBT list.
func DecodePistonRuntimeNBT(list nbt.List) []PistonRuntimeEntrySnapshot {
	if len(list.Elems) == 0 {
		return nil
	}
	out := make([]PistonRuntimeEntrySnapshot, 0, len(list.Elems))
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		var pulseStart, lastExt uint64
		if t, ok := comp.Get("pulse_start_tick"); ok {
			if v, ok := t.(nbt.Long); ok && v >= 0 {
				pulseStart = uint64(v)
			}
		}
		if t, ok := comp.Get("last_extended_tick"); ok {
			if v, ok := t.(nbt.Long); ok && v >= 0 {
				lastExt = uint64(v)
			}
		}
		var pushed, spit bool
		if t, ok := comp.Get("pushed_on_pulse"); ok {
			if v, ok := t.(nbt.Byte); ok {
				pushed = v != 0
			}
		}
		if t, ok := comp.Get("spit_on_retract"); ok {
			if v, ok := t.(nbt.Byte); ok {
				spit = v != 0
			}
		}
		var act uint8
		if t, ok := comp.Get("pending_action"); ok {
			if v, ok := t.(nbt.Byte); ok && v >= 0 {
				act = uint8(v)
			}
		}
		out = append(out, PistonRuntimeEntrySnapshot{
			X:                 int(nbtAsInt(comp, "x")),
			Y:                 int(nbtAsInt(comp, "y")),
			Z:                 int(nbtAsInt(comp, "z")),
			PulseStartTick:    pulseStart,
			LastExtendedTick:  lastExt,
			PushedOnThisPulse: pushed,
			PendingAction:     act,
			SpitOnRetract:     spit,
		})
	}
	return out
}

// PistonDirection3DData maps a 6-way direction ("down", "up", "north", "south",
// "west", "east") to its vanilla Direction 3D data value (0..5), used in
// PistonMovingBlockEntity NBT ("facing": Direction.LEGACY_ID_CODEC).
func PistonDirection3DData(facing string) int32 {
	switch strings.ToLower(strings.TrimSpace(facing)) {
	case "down":
		return 0
	case "up":
		return 1
	case "north":
		return 2
	case "south":
		return 3
	case "west":
		return 4
	case "east":
		return 5
	default:
		return 0
	}
}

// PistonDirectionFrom3DData maps a vanilla Direction 3D data value (0..5) to
// its direction name ("down", "up", "north", "south", "west", "east").
func PistonDirectionFrom3DData(id int32) string {
	switch id {
	case 0:
		return "down"
	case 1:
		return "up"
	case 2:
		return "north"
	case 3:
		return "south"
	case 4:
		return "west"
	case 5:
		return "east"
	default:
		return "down"
	}
}

// ToNBT serializes the PistonMovingBlockEntity into a vanilla 26.1.2 block entity
// NBT compound (`id: "minecraft:piston"`, `x`, `y`, `z`, `blockState`, `facing`,
// `progress`, `extending`, `source`).
func (be PistonMovingBlockEntity) ToNBT() *nbt.Compound {
	stateComp := nbt.NewCompound()
	if info, ok := stateByID(be.MovedState); ok && info.Name != "" {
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

	var extByte, srcByte int8
	if be.Extending {
		extByte = 1
	}
	if be.IsSourcePiston {
		srcByte = 1
	}
	savedProgress := be.ProgressO
	if savedProgress == 0 && be.Progress > 0 {
		savedProgress = be.Progress
	}

	return nbt.NewCompound().
		Set("id", nbt.String(PistonBlockEntityID)).
		Set("x", nbt.Int(int32(be.X))).
		Set("y", nbt.Int(int32(be.Y))).
		Set("z", nbt.Int(int32(be.Z))).
		Set("blockState", stateComp).
		Set("facing", nbt.Int(PistonDirection3DData(be.Facing))).
		Set("progress", nbt.Float(savedProgress)).
		Set("extending", nbt.Byte(extByte)).
		Set("source", nbt.Byte(srcByte))
}

// PistonMovingBlockEntityFromNBT deserializes a PistonMovingBlockEntity from a
// vanilla 26.1.2 `minecraft:piston` block entity NBT compound.
func PistonMovingBlockEntityFromNBT(c *nbt.Compound) (*PistonMovingBlockEntity, error) {
	if c == nil {
		return &PistonMovingBlockEntity{MovedState: StateAir, Facing: "down"}, nil
	}
	movedState := StateAir
	if bsTag, ok := c.Get("blockState"); ok {
		if bsComp, ok := bsTag.(*nbt.Compound); ok && bsComp != nil {
			var blockName string
			if nTag, ok := bsComp.Get("Name"); ok {
				if ns, ok := nTag.(nbt.String); ok {
					blockName = string(ns)
				}
			}
			var props map[string]string
			if pTag, ok := bsComp.Get("Properties"); ok {
				if pComp, ok := pTag.(*nbt.Compound); ok && pComp != nil && pComp.Len() > 0 {
					props = make(map[string]string, pComp.Len())
					for _, k := range pComp.Keys() {
						if tv, ok := pComp.Get(k); ok {
							if sv, ok := tv.(nbt.String); ok {
								props[k] = string(sv)
							}
						}
					}
				}
			}
			if blockName != "" {
				if st, ok := nameToStateID(blockName, props); ok {
					movedState = st
				} else if st, ok := BlockStateByName(blockName, props); ok {
					movedState = st
				}
			}
		}
	}

	facing := "down"
	if fTag, ok := c.Get("facing"); ok {
		switch v := fTag.(type) {
		case nbt.Int:
			facing = PistonDirectionFrom3DData(int32(v))
		case nbt.Byte:
			facing = PistonDirectionFrom3DData(int32(v))
		case nbt.Short:
			facing = PistonDirectionFrom3DData(int32(v))
		case nbt.String:
			facing = strings.ToLower(strings.TrimSpace(string(v)))
		}
	}

	var progress float32
	if pTag, ok := c.Get("progress"); ok {
		switch v := pTag.(type) {
		case nbt.Float:
			progress = float32(v)
		case nbt.Double:
			progress = float32(v)
		}
	}
	if progress < 0 {
		progress = 0
	} else if progress > 1 {
		progress = 1
	}

	var extending, isSource bool
	if eTag, ok := c.Get("extending"); ok {
		if b, ok := eTag.(nbt.Byte); ok {
			extending = b != 0
		}
	}
	if sTag, ok := c.Get("source"); ok {
		if b, ok := sTag.(nbt.Byte); ok {
			isSource = b != 0
		}
	}

	return &PistonMovingBlockEntity{
		X:              int(nbtAsInt(c, "x")),
		Y:              int(nbtAsInt(c, "y")),
		Z:              int(nbtAsInt(c, "z")),
		MovedState:     movedState,
		Facing:         facing,
		Extending:      extending,
		IsSourcePiston: isSource,
		Progress:       progress,
		ProgressO:      progress,
	}, nil
}

// --- Chunk `.mca` & Redstone Runtime Persistence for `PistonMovingBlockEntity` ---

func (c *Cache) syncChunkPistonBlockEntitiesToSnapshot(cx, cz int32, snapshot *Chunk) {
	if c == nil || snapshot == nil {
		return
	}
	// Strip any stale `minecraft:piston` entries on snapshot first.
	dstRaw := snapshot.rawBlockEntities[:0]
	for _, rawBE := range snapshot.rawBlockEntities {
		if rawBE == nil {
			continue
		}
		if idTag, ok := rawBE.Get("id"); ok {
			if idStr, ok := idTag.(nbt.String); ok && (string(idStr) == PistonBlockEntityID || string(idStr) == "piston") {
				continue
			}
		}
		dstRaw = append(dstRaw, rawBE)
	}
	snapshot.rawBlockEntities = dstRaw

	dstStruct := snapshot.blockEntities[:0]
	for _, sbe := range snapshot.blockEntities {
		if sbe.ID == PistonBlockEntityID || sbe.ID == "piston" {
			continue
		}
		dstStruct = append(dstStruct, sbe)
	}
	snapshot.blockEntities = dstStruct

	v, ok := pistonTrackers.Load(c)
	if !ok || v == nil {
		return
	}
	tr := v.(*pistonRuntimeTracker)
	tr.mu.Lock()
	var active []PistonMovingBlockEntity
	for pos, be := range tr.movingBlocks {
		if int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			active = append(active, be)
		}
	}
	tr.mu.Unlock()

	sort.Slice(active, func(i, j int) bool {
		if active[i].Y != active[j].Y {
			return active[i].Y < active[j].Y
		}
		if active[i].Z != active[j].Z {
			return active[i].Z < active[j].Z
		}
		return active[i].X < active[j].X
	})
	for _, be := range active {
		snapshot.blockEntities = append(snapshot.blockEntities, StructureBlockEntity{
			ID: PistonBlockEntityID,
			X:  be.X,
			Y:  be.Y,
			Z:  be.Z,
		})
		snapshot.rawBlockEntities = append(snapshot.rawBlockEntities, be.ToNBT())
	}
}

func (c *Cache) importChunkPistonBlockEntitiesFromChunk(ch *Chunk) {
	if c == nil || ch == nil {
		return
	}
	ch.mu.Lock()
	rawList := make([]*nbt.Compound, len(ch.rawBlockEntities))
	copy(rawList, ch.rawBlockEntities)
	ch.mu.Unlock()

	for _, rawBE := range rawList {
		if rawBE == nil {
			continue
		}
		idTag, ok := rawBE.Get("id")
		if !ok {
			continue
		}
		idStr, ok := idTag.(nbt.String)
		if !ok || (string(idStr) != PistonBlockEntityID && string(idStr) != "piston") {
			continue
		}
		decoded, err := PistonMovingBlockEntityFromNBT(rawBE)
		if err != nil || decoded == nil {
			continue
		}
		c.setPistonMovingBlockEntityInternal(*decoded, false)
	}
}

// UnloadChunkMovingPistons extracts and removes all `PistonMovingBlockEntity`
// entries in chunk `(cx, cz)`.
func (c *Cache) UnloadChunkMovingPistons(cx, cz int32) []PistonMovingBlockEntity {
	if c == nil {
		return nil
	}
	tr := c.pistonTracker()
	tr.mu.Lock()
	var out []PistonMovingBlockEntity
	for pos, be := range tr.movingBlocks {
		if int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			out = append(out, be)
			delete(tr.movingBlocks, pos)
		}
	}
	tr.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Y != out[j].Y {
			return out[i].Y < out[j].Y
		}
		if out[i].Z != out[j].Z {
			return out[i].Z < out[j].Z
		}
		return out[i].X < out[j].X
	})
	return out
}

// EncodeMovingPistonsNBT encodes a slice of `PistonMovingBlockEntity` into a
// compound NBT list using exact vanilla `minecraft:piston` tags.
func EncodeMovingPistonsNBT(entries []PistonMovingBlockEntity) nbt.List {
	if len(entries) == 0 {
		return nbt.List{ElemID: nbt.TagEnd}
	}
	elems := make([]nbt.Tag, 0, len(entries))
	for _, be := range entries {
		elems = append(elems, be.ToNBT())
	}
	return nbt.List{
		ElemID: nbt.TagCompound,
		Elems:  elems,
	}
}

// ImportMovingPistonsNBT decodes and registers `PistonMovingBlockEntity`
// entries onto `c` from an NBT list.
func (c *Cache) ImportMovingPistonsNBT(list nbt.List) int {
	if c == nil || len(list.Elems) == 0 {
		return 0
	}
	count := 0
	for _, elem := range list.Elems {
		comp, ok := elem.(*nbt.Compound)
		if !ok || comp == nil {
			continue
		}
		decoded, err := PistonMovingBlockEntityFromNBT(comp)
		if err != nil || decoded == nil {
			continue
		}
		c.setPistonMovingBlockEntityInternal(*decoded, false)
		count++
	}
	return count
}
