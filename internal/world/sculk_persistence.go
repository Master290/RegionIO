package world

import (
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
)

// EncodeSculkSensorBlockEntityNBT builds a pure vanilla 26.1.2 `block_entities`
// NBT compound for `minecraft:sculk_sensor` or `minecraft:calibrated_sculk_sensor`.
func EncodeSculkSensorBlockEntityNBT(calibrated bool, x, y, z, lastFreq int, listener VibrationSystemData) *nbt.Compound {
	id := "minecraft:sculk_sensor"
	if calibrated {
		id = "minecraft:calibrated_sculk_sensor"
	}
	if lastFreq < 0 {
		lastFreq = 0
	} else if lastFreq > 15 {
		lastFreq = 15
	}
	return nbt.NewCompound().
		Set("id", nbt.String(id)).
		Set("x", nbt.Int(x)).
		Set("y", nbt.Int(y)).
		Set("z", nbt.Int(z)).
		Set("keepPacked", nbt.Byte(0)).
		Set("last_vibration_frequency", nbt.Int(lastFreq)).
		Set("listener", listener.ToNBT())
}

// EncodeSculkShriekerBlockEntityNBT builds a pure vanilla 26.1.2 `block_entities`
// NBT compound for `minecraft:sculk_shrieker`.
func EncodeSculkShriekerBlockEntityNBT(x, y, z, warningLevel int, listener VibrationSystemData) *nbt.Compound {
	if warningLevel < 0 {
		warningLevel = 0
	}
	return nbt.NewCompound().
		Set("id", nbt.String("minecraft:sculk_shrieker")).
		Set("x", nbt.Int(x)).
		Set("y", nbt.Int(y)).
		Set("z", nbt.Int(z)).
		Set("keepPacked", nbt.Byte(0)).
		Set("warning_level", nbt.Int(warningLevel)).
		Set("listener", listener.ToNBT())
}

// EncodeSculkCatalystBlockEntityNBT builds a pure vanilla 26.1.2 `block_entities`
// NBT compound for `minecraft:sculk_catalyst`.
func EncodeSculkCatalystBlockEntityNBT(x, y, z int, cursors []SculkChargeCursor) *nbt.Compound {
	elemID := byte(nbt.TagEnd)
	var elems []nbt.Tag
	if len(cursors) > 0 {
		elemID = nbt.TagCompound
		elems = make([]nbt.Tag, 0, len(cursors))
		for _, cur := range cursors {
			elems = append(elems, cur.ToNBT())
		}
	}
	return nbt.NewCompound().
		Set("id", nbt.String("minecraft:sculk_catalyst")).
		Set("x", nbt.Int(x)).
		Set("y", nbt.Int(y)).
		Set("z", nbt.Int(z)).
		Set("keepPacked", nbt.Byte(0)).
		Set("cursors", nbt.List{ElemID: elemID, Elems: elems})
}

// --- Per-Cache Sculk Block Entity Runtime & Anvil `.mca` Persistence ---

// WorldSculkSensorState holds the chunk-persisted state of a sensor on `*Cache`.
type WorldSculkSensorState struct {
	X, Y, Z                int
	Calibrated             bool
	LastVibrationFrequency int
	PhaseTicks             int
	Listener               VibrationSystemData
}

// WorldSculkShriekerState holds the chunk-persisted state of a shrieker on `*Cache`.
type WorldSculkShriekerState struct {
	X, Y, Z        int
	WarningLevel   int
	ShriekingTicks int
	Listener       VibrationSystemData
}

// WorldSculkCatalystState holds the chunk-persisted state of a catalyst on `*Cache`.
type WorldSculkCatalystState struct {
	X, Y, Z    int
	BloomTicks int
	Cursors    []SculkChargeCursor
}

type worldSculkTracker struct {
	mu             sync.Mutex
	sensors        map[BlockPos]*WorldSculkSensorState
	shriekers      map[BlockPos]*WorldSculkShriekerState
	catalysts      map[BlockPos]*WorldSculkCatalystState
	importedChunks map[[2]int32]bool
}

var sculkTrackers sync.Map // map[*Cache]*worldSculkTracker

func init() {
	registerCacheCleanup(func(c *Cache) {
		sculkTrackers.Delete(c)
	})
}

func (c *Cache) getSculkTracker() *worldSculkTracker {
	if v, ok := sculkTrackers.Load(c); ok {
		return v.(*worldSculkTracker)
	}
	actual, _ := sculkTrackers.LoadOrStore(c, &worldSculkTracker{
		sensors:        make(map[BlockPos]*WorldSculkSensorState),
		shriekers:      make(map[BlockPos]*WorldSculkShriekerState),
		catalysts:      make(map[BlockPos]*WorldSculkCatalystState),
		importedChunks: make(map[[2]int32]bool),
	})
	return actual.(*worldSculkTracker)
}

// SetWorldSculkSensorState updates c's sculk sensor block entity state at (x, y, z).
func (c *Cache) SetWorldSculkSensorState(st WorldSculkSensorState) {
	if c == nil {
		return
	}
	tr := c.getSculkTracker()
	cp := st
	cp.Listener = st.Listener.Clone()
	tr.mu.Lock()
	tr.sensors[BlockPos{X: st.X, Y: st.Y, Z: st.Z}] = &cp
	tr.mu.Unlock()
}

// GetWorldSculkSensorState returns c's sculk sensor block entity state at (x, y, z).
func (c *Cache) GetWorldSculkSensorState(x, y, z int) (WorldSculkSensorState, bool) {
	if c == nil {
		return WorldSculkSensorState{}, false
	}
	v, ok := sculkTrackers.Load(c)
	if !ok {
		return WorldSculkSensorState{}, false
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	s := tr.sensors[BlockPos{X: x, Y: y, Z: z}]
	if s == nil {
		return WorldSculkSensorState{}, false
	}
	cp := *s
	cp.Listener = s.Listener.Clone()
	return cp, true
}

// DeleteWorldSculkSensorState removes any sculk sensor state at (x, y, z) on c.
func (c *Cache) DeleteWorldSculkSensorState(x, y, z int) {
	if c == nil {
		return
	}
	if v, ok := sculkTrackers.Load(c); ok {
		tr := v.(*worldSculkTracker)
		tr.mu.Lock()
		delete(tr.sensors, BlockPos{X: x, Y: y, Z: z})
		tr.mu.Unlock()
	}
}

// SetWorldSculkShriekerState updates c's sculk shrieker block entity state at (x, y, z).
func (c *Cache) SetWorldSculkShriekerState(st WorldSculkShriekerState) {
	if c == nil {
		return
	}
	tr := c.getSculkTracker()
	cp := st
	cp.Listener = st.Listener.Clone()
	tr.mu.Lock()
	tr.shriekers[BlockPos{X: st.X, Y: st.Y, Z: st.Z}] = &cp
	tr.mu.Unlock()
}

// GetWorldSculkShriekerState returns c's sculk shrieker block entity state at (x, y, z).
func (c *Cache) GetWorldSculkShriekerState(x, y, z int) (WorldSculkShriekerState, bool) {
	if c == nil {
		return WorldSculkShriekerState{}, false
	}
	v, ok := sculkTrackers.Load(c)
	if !ok {
		return WorldSculkShriekerState{}, false
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	s := tr.shriekers[BlockPos{X: x, Y: y, Z: z}]
	if s == nil {
		return WorldSculkShriekerState{}, false
	}
	cp := *s
	cp.Listener = s.Listener.Clone()
	return cp, true
}

// DeleteWorldSculkShriekerState removes any sculk shrieker state at (x, y, z) on c.
func (c *Cache) DeleteWorldSculkShriekerState(x, y, z int) {
	if c == nil {
		return
	}
	if v, ok := sculkTrackers.Load(c); ok {
		tr := v.(*worldSculkTracker)
		tr.mu.Lock()
		delete(tr.shriekers, BlockPos{X: x, Y: y, Z: z})
		tr.mu.Unlock()
	}
}

// SetWorldSculkCatalystState updates c's sculk catalyst block entity state at (x, y, z).
func (c *Cache) SetWorldSculkCatalystState(st WorldSculkCatalystState) {
	if c == nil {
		return
	}
	tr := c.getSculkTracker()
	cp := WorldSculkCatalystState{
		X:          st.X,
		Y:          st.Y,
		Z:          st.Z,
		BloomTicks: st.BloomTicks,
		Cursors:    make([]SculkChargeCursor, len(st.Cursors)),
	}
	for i := range st.Cursors {
		cp.Cursors[i] = st.Cursors[i].Clone()
	}
	tr.mu.Lock()
	tr.catalysts[BlockPos{X: st.X, Y: st.Y, Z: st.Z}] = &cp
	tr.mu.Unlock()
}

// GetWorldSculkCatalystState returns c's sculk catalyst block entity state at (x, y, z).
func (c *Cache) GetWorldSculkCatalystState(x, y, z int) (WorldSculkCatalystState, bool) {
	if c == nil {
		return WorldSculkCatalystState{}, false
	}
	v, ok := sculkTrackers.Load(c)
	if !ok {
		return WorldSculkCatalystState{}, false
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	s := tr.catalysts[BlockPos{X: x, Y: y, Z: z}]
	if s == nil {
		return WorldSculkCatalystState{}, false
	}
	cp := WorldSculkCatalystState{
		X:          s.X,
		Y:          s.Y,
		Z:          s.Z,
		BloomTicks: s.BloomTicks,
		Cursors:    make([]SculkChargeCursor, len(s.Cursors)),
	}
	for i := range s.Cursors {
		cp.Cursors[i] = s.Cursors[i].Clone()
	}
	return cp, true
}

// DeleteWorldSculkCatalystState removes any sculk catalyst state at (x, y, z) on c.
func (c *Cache) DeleteWorldSculkCatalystState(x, y, z int) {
	if c == nil {
		return
	}
	if v, ok := sculkTrackers.Load(c); ok {
		tr := v.(*worldSculkTracker)
		tr.mu.Lock()
		delete(tr.catalysts, BlockPos{X: x, Y: y, Z: z})
		tr.mu.Unlock()
	}
}

// DrainImportedSculkSnapshots returns and clears the set of chunks newly imported
// from `.mca` on c since the last call, along with all sculk block entities in those chunks.
func (c *Cache) DrainImportedSculkSnapshots() (sensors []WorldSculkSensorState, shriekers []WorldSculkShriekerState, catalysts []WorldSculkCatalystState) {
	if c == nil {
		return nil, nil, nil
	}
	v, ok := sculkTrackers.Load(c)
	if !ok {
		return nil, nil, nil
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.importedChunks) == 0 {
		return nil, nil, nil
	}
	for pos, s := range tr.sensors {
		ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
		if tr.importedChunks[ck] && s != nil {
			cp := *s
			cp.Listener = s.Listener.Clone()
			sensors = append(sensors, cp)
		}
	}
	for pos, s := range tr.shriekers {
		ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
		if tr.importedChunks[ck] && s != nil {
			cp := *s
			cp.Listener = s.Listener.Clone()
			shriekers = append(shriekers, cp)
		}
	}
	for pos, s := range tr.catalysts {
		ck := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
		if tr.importedChunks[ck] && s != nil {
			cp := WorldSculkCatalystState{
				X:          s.X,
				Y:          s.Y,
				Z:          s.Z,
				BloomTicks: s.BloomTicks,
				Cursors:    make([]SculkChargeCursor, len(s.Cursors)),
			}
			for i := range s.Cursors {
				cp.Cursors[i] = s.Cursors[i].Clone()
			}
			catalysts = append(catalysts, cp)
		}
	}
	clear(tr.importedChunks)
	return sensors, shriekers, catalysts
}

// SculkSensorComparatorSignalAt returns the vanilla 26.1.2 analog comparator
// output (`SculkSensorBlock.getAnalogOutputSignal`) at (x, y, z) on c:
// `last_vibration_frequency` (`1..15`) ONLY while `sculk_sensor_phase == "active"`,
// and `0` during `"cooldown"` or `"inactive"`.
func (c *Cache) SculkSensorComparatorSignalAt(x, y, z int) int {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return 0
	}
	phase, _, _, _, _, ok := ParseSculkSensorState(c.GetBlock(x, y, z))
	if !ok || phase != SculkSensorPhaseActive {
		return 0
	}
	if st, exists := c.GetWorldSculkSensorState(x, y, z); exists {
		return clampPower(st.LastVibrationFrequency)
	}
	return 0
}

func isSculkBlockEntityID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "minecraft:sculk_sensor", "sculk_sensor",
		"minecraft:calibrated_sculk_sensor", "calibrated_sculk_sensor",
		"minecraft:sculk_shrieker", "sculk_shrieker",
		"minecraft:sculk_catalyst", "sculk_catalyst":
		return true
	default:
		return false
	}
}

func (c *Cache) activeSculkChunks() [][2]int32 {
	if c == nil {
		return nil
	}
	v, ok := sculkTrackers.Load(c)
	if !ok || v == nil {
		return nil
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	seen := make(map[[2]int32]bool)
	var out [][2]int32
	add := func(x, z int) {
		ck := [2]int32{int32(x >> 4), int32(z >> 4)}
		if !seen[ck] {
			seen[ck] = true
			out = append(out, ck)
		}
	}
	for pos := range tr.sensors {
		add(pos.X, pos.Z)
	}
	for pos := range tr.shriekers {
		add(pos.X, pos.Z)
	}
	for pos := range tr.catalysts {
		add(pos.X, pos.Z)
	}
	return out
}

func (c *Cache) syncChunkSculkToSnapshot(cx, cz int32, snapshot *Chunk) {
	if c == nil || snapshot == nil {
		return
	}
	v, hasTracker := sculkTrackers.Load(c)
	if !hasTracker || v == nil {
		return
	}
	tr := v.(*worldSculkTracker)
	tr.mu.Lock()
	var sensors []WorldSculkSensorState
	for pos, s := range tr.sensors {
		if s != nil && int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			cp := *s
			cp.Listener = s.Listener.Clone()
			sensors = append(sensors, cp)
		}
	}
	var shriekers []WorldSculkShriekerState
	for pos, s := range tr.shriekers {
		if s != nil && int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			cp := *s
			cp.Listener = s.Listener.Clone()
			shriekers = append(shriekers, cp)
		}
	}
	var catalysts []WorldSculkCatalystState
	for pos, s := range tr.catalysts {
		if s != nil && int32(pos.X>>4) == cx && int32(pos.Z>>4) == cz {
			cp := WorldSculkCatalystState{
				X:          s.X,
				Y:          s.Y,
				Z:          s.Z,
				BloomTicks: s.BloomTicks,
				Cursors:    make([]SculkChargeCursor, len(s.Cursors)),
			}
			for i := range s.Cursors {
				cp.Cursors[i] = s.Cursors[i].Clone()
			}
			catalysts = append(catalysts, cp)
		}
	}
	tr.mu.Unlock()

	if len(sensors) == 0 && len(shriekers) == 0 && len(catalysts) == 0 {
		return
	}

	replacedPos := make(map[[3]int]bool, len(sensors)+len(shriekers)+len(catalysts))
	for _, s := range sensors {
		replacedPos[[3]int{s.X, s.Y, s.Z}] = true
	}
	for _, s := range shriekers {
		replacedPos[[3]int{s.X, s.Y, s.Z}] = true
	}
	for _, s := range catalysts {
		replacedPos[[3]int{s.X, s.Y, s.Z}] = true
	}

	dstRaw := snapshot.rawBlockEntities[:0]
	for _, rawBE := range snapshot.rawBlockEntities {
		if rawBE == nil {
			continue
		}
		p := [3]int{int(nbtAsInt(rawBE, "x")), int(nbtAsInt(rawBE, "y")), int(nbtAsInt(rawBE, "z"))}
		if replacedPos[p] {
			continue
		}
		dstRaw = append(dstRaw, rawBE)
	}
	snapshot.rawBlockEntities = dstRaw

	dstStruct := snapshot.blockEntities[:0]
	for _, sbe := range snapshot.blockEntities {
		if replacedPos[[3]int{sbe.X, sbe.Y, sbe.Z}] {
			continue
		}
		dstStruct = append(dstStruct, sbe)
	}
	snapshot.blockEntities = dstStruct

	// Strip duplicate sculk block_ticks at these positions before exporting exact phase timers.
	if len(snapshot.persistedTicks) > 0 {
		keptTicks := snapshot.persistedTicks[:0]
		for _, pt := range snapshot.persistedTicks {
			if replacedPos[[3]int{pt.X, pt.Y, pt.Z}] && isSculkBlockEntityID(pt.BlockID) {
				continue
			}
			keptTicks = append(keptTicks, pt)
		}
		snapshot.persistedTicks = keptTicks
	}

	sort.Slice(sensors, func(i, j int) bool {
		if sensors[i].Y != sensors[j].Y {
			return sensors[i].Y < sensors[j].Y
		}
		if sensors[i].Z != sensors[j].Z {
			return sensors[i].Z < sensors[j].Z
		}
		return sensors[i].X < sensors[j].X
	})
	for _, s := range sensors {
		lx, lz := s.X&15, s.Z&15
		phase, _, _, cal, _, ok := ParseSculkSensorState(snapshot.GetBlock(lx, s.Y, lz))
		if !ok {
			continue
		}
		id := "minecraft:sculk_sensor"
		if cal {
			id = "minecraft:calibrated_sculk_sensor"
		}
		snapshot.blockEntities = append(snapshot.blockEntities, StructureBlockEntity{
			ID: id, X: s.X, Y: s.Y, Z: s.Z,
		})
		snapshot.rawBlockEntities = append(snapshot.rawBlockEntities,
			EncodeSculkSensorBlockEntityNBT(cal, s.X, s.Y, s.Z, s.LastVibrationFrequency, s.Listener))
		if (phase == SculkSensorPhaseActive || phase == SculkSensorPhaseCooldown) && s.PhaseTicks > 0 {
			snapshot.persistedTicks = append(snapshot.persistedTicks, ScheduledBlockTickEntry{
				BlockID:  id,
				X:        s.X,
				Y:        s.Y,
				Z:        s.Z,
				Delay:    s.PhaseTicks,
				Priority: int(TickPriorityNormal),
				Kind:     UpdateRedstone,
			})
		}
	}

	sort.Slice(shriekers, func(i, j int) bool {
		if shriekers[i].Y != shriekers[j].Y {
			return shriekers[i].Y < shriekers[j].Y
		}
		if shriekers[i].Z != shriekers[j].Z {
			return shriekers[i].Z < shriekers[j].Z
		}
		return shriekers[i].X < shriekers[j].X
	})
	for _, s := range shriekers {
		lx, lz := s.X&15, s.Z&15
		_, shrieking, _, ok := ParseSculkShriekerState(snapshot.GetBlock(lx, s.Y, lz))
		if !ok {
			continue
		}
		snapshot.blockEntities = append(snapshot.blockEntities, StructureBlockEntity{
			ID: "minecraft:sculk_shrieker", X: s.X, Y: s.Y, Z: s.Z,
		})
		snapshot.rawBlockEntities = append(snapshot.rawBlockEntities,
			EncodeSculkShriekerBlockEntityNBT(s.X, s.Y, s.Z, s.WarningLevel, s.Listener))
		if shrieking && s.ShriekingTicks > 0 {
			snapshot.persistedTicks = append(snapshot.persistedTicks, ScheduledBlockTickEntry{
				BlockID:  "minecraft:sculk_shrieker",
				X:        s.X,
				Y:        s.Y,
				Z:        s.Z,
				Delay:    s.ShriekingTicks,
				Priority: int(TickPriorityNormal),
				Kind:     UpdateRedstone,
			})
		}
	}

	sort.Slice(catalysts, func(i, j int) bool {
		if catalysts[i].Y != catalysts[j].Y {
			return catalysts[i].Y < catalysts[j].Y
		}
		if catalysts[i].Z != catalysts[j].Z {
			return catalysts[i].Z < catalysts[j].Z
		}
		return catalysts[i].X < catalysts[j].X
	})
	for _, s := range catalysts {
		lx, lz := s.X&15, s.Z&15
		bloom, ok := ParseSculkCatalystState(snapshot.GetBlock(lx, s.Y, lz))
		if !ok {
			continue
		}
		snapshot.blockEntities = append(snapshot.blockEntities, StructureBlockEntity{
			ID: "minecraft:sculk_catalyst", X: s.X, Y: s.Y, Z: s.Z,
		})
		snapshot.rawBlockEntities = append(snapshot.rawBlockEntities,
			EncodeSculkCatalystBlockEntityNBT(s.X, s.Y, s.Z, s.Cursors))
		if bloom && s.BloomTicks > 0 {
			snapshot.persistedTicks = append(snapshot.persistedTicks, ScheduledBlockTickEntry{
				BlockID:  "minecraft:sculk_catalyst",
				X:        s.X,
				Y:        s.Y,
				Z:        s.Z,
				Delay:    s.BloomTicks,
				Priority: int(TickPriorityNormal),
				Kind:     UpdateRedstone,
			})
		}
	}
	if len(snapshot.persistedTicks) > 1 {
		sortScheduledTickEntries(snapshot.persistedTicks)
	}
}

func (c *Cache) importChunkSculkFromChunk(ch *Chunk) []ScheduledBlockTickEntry {
	if c == nil || ch == nil {
		return nil
	}
	ch.mu.Lock()
	rawList := make([]*nbt.Compound, len(ch.rawBlockEntities))
	copy(rawList, ch.rawBlockEntities)
	ticks := make([]ScheduledBlockTickEntry, len(ch.persistedTicks))
	copy(ticks, ch.persistedTicks)
	ch.mu.Unlock()

	tickDelayByPos := make(map[BlockPos]int)
	remainingTicks := make([]ScheduledBlockTickEntry, 0, len(ticks))
	for _, t := range ticks {
		if isSculkBlockEntityID(t.BlockID) {
			if t.Delay > 0 {
				tickDelayByPos[BlockPos{X: t.X, Y: t.Y, Z: t.Z}] = t.Delay
			}
			continue
		}
		remainingTicks = append(remainingTicks, t)
	}

	hasSculk := len(tickDelayByPos) > 0
	if !hasSculk {
		for _, comp := range rawList {
			if comp == nil {
				continue
			}
			if idTag, ok := comp.Get("id"); ok {
				if idStr, ok := idTag.(nbt.String); ok && isSculkBlockEntityID(string(idStr)) {
					hasSculk = true
					break
				}
			}
		}
	}
	if !hasSculk {
		return ticks
	}

	tr := c.getSculkTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()

	importedAny := false
	for _, comp := range rawList {
		if comp == nil {
			continue
		}
		idTag, ok := comp.Get("id")
		if !ok {
			continue
		}
		idStr, ok := idTag.(nbt.String)
		if !ok {
			continue
		}
		x := int(nbtAsInt(comp, "x"))
		y := int(nbtAsInt(comp, "y"))
		z := int(nbtAsInt(comp, "z"))
		pos := BlockPos{X: x, Y: y, Z: z}
		idNorm := strings.ToLower(strings.TrimSpace(string(idStr)))
		if !strings.HasPrefix(idNorm, "minecraft:") {
			idNorm = "minecraft:" + idNorm
		}

		switch idNorm {
		case "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor":
			st := &WorldSculkSensorState{
				X:          x,
				Y:          y,
				Z:          z,
				Calibrated: idNorm == "minecraft:calibrated_sculk_sensor",
				Listener:   NewVibrationSystemData(),
			}
			if fTag, ok := comp.Get("last_vibration_frequency"); ok {
				if fv, ok := fTag.(nbt.Int); ok {
					st.LastVibrationFrequency = int(fv)
				}
			}
			if lTag, ok := comp.Get("listener"); ok {
				if lComp, ok := lTag.(*nbt.Compound); ok {
					st.Listener = VibrationSystemDataFromNBT(lComp)
				}
			}
			if d := tickDelayByPos[pos]; d > 0 {
				st.PhaseTicks = d
			} else {
				phase, _, _, cal, _, ok := ParseSculkSensorState(ch.GetBlock(x&15, y, z&15))
				if ok {
					switch phase {
					case SculkSensorPhaseActive:
						if cal {
							st.PhaseTicks = CalibratedSculkSensorActiveTicks
						} else {
							st.PhaseTicks = SculkSensorActiveTicks
						}
					case SculkSensorPhaseCooldown:
						st.PhaseTicks = SculkSensorCooldownTicks
					}
				}
			}
			tr.sensors[pos] = st
			importedAny = true

		case "minecraft:sculk_shrieker":
			st := &WorldSculkShriekerState{
				X:        x,
				Y:        y,
				Z:        z,
				Listener: NewVibrationSystemData(),
			}
			if wTag, ok := comp.Get("warning_level"); ok {
				if wv, ok := wTag.(nbt.Int); ok {
					st.WarningLevel = int(wv)
				}
			}
			if lTag, ok := comp.Get("listener"); ok {
				if lComp, ok := lTag.(*nbt.Compound); ok {
					st.Listener = VibrationSystemDataFromNBT(lComp)
				}
			}
			if d := tickDelayByPos[pos]; d > 0 {
				st.ShriekingTicks = d
			} else if _, shrieking, _, ok := ParseSculkShriekerState(ch.GetBlock(x&15, y, z&15)); ok && shrieking {
				st.ShriekingTicks = SculkShriekerDurationTicks
			}
			tr.shriekers[pos] = st
			importedAny = true

		case "minecraft:sculk_catalyst":
			st := &WorldSculkCatalystState{
				X: x,
				Y: y,
				Z: z,
			}
			if cTag, ok := comp.Get("cursors"); ok {
				if list, ok := cTag.(nbt.List); ok {
					for _, el := range list.Elems {
						if cComp, ok := el.(*nbt.Compound); ok {
							if cur, valid := SculkChargeCursorFromNBT(cComp); valid && len(st.Cursors) < SculkSpreaderMaxCursors {
								st.Cursors = append(st.Cursors, cur)
							}
						}
					}
				}
			}
			if d := tickDelayByPos[pos]; d > 0 {
				st.BloomTicks = d
			} else if bloom, ok := ParseSculkCatalystState(ch.GetBlock(x&15, y, z&15)); ok && bloom {
				st.BloomTicks = SculkCatalystBloomTicks
			}
			tr.catalysts[pos] = st
			importedAny = true
		}
	}

	// Also recover any sculk block_ticks whose block had no explicit rawBlockEntities entry.
	for pos, d := range tickDelayByPos {
		bState := ch.GetBlock(pos.X&15, pos.Y, pos.Z&15)
		if _, _, _, cal, _, ok := ParseSculkSensorState(bState); ok {
			if _, exists := tr.sensors[pos]; !exists {
				tr.sensors[pos] = &WorldSculkSensorState{
					X: pos.X, Y: pos.Y, Z: pos.Z, Calibrated: cal, PhaseTicks: d, Listener: NewVibrationSystemData(),
				}
				importedAny = true
			}
		} else if IsSculkShriekerBlock(bState) {
			if _, exists := tr.shriekers[pos]; !exists {
				tr.shriekers[pos] = &WorldSculkShriekerState{
					X: pos.X, Y: pos.Y, Z: pos.Z, ShriekingTicks: d, Listener: NewVibrationSystemData(),
				}
				importedAny = true
			}
		} else if IsSculkCatalystBlock(bState) {
			if _, exists := tr.catalysts[pos]; !exists {
				tr.catalysts[pos] = &WorldSculkCatalystState{
					X: pos.X, Y: pos.Y, Z: pos.Z, BloomTicks: d,
				}
				importedAny = true
			}
		}
	}

	if importedAny {
		tr.importedChunks[[2]int32{ch.X, ch.Z}] = true
	}
	return remainingTicks
}
