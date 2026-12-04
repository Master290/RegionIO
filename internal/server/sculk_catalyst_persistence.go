package server

import (
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// --- Sculk Catalyst & SculkSpreader Cursor Mechanics ---

// TriggerSculkCatalystOnMobDeath checks whether a mob dying at (mobX, mobY, mobZ)
// in dim with xpReward (> 0) is within integer `BlockPos.distSqr <= 64` (radius 8)
// of a `minecraft:sculk_catalyst` (`SculkCatalystBlockEntity$CatalystListener`,
// NOT occluded by wool!). If so, the closest catalyst blooms (`8` ticks), spawns
// `SculkSpreader` `ChargeCursor`s at `BlockPos.containing(mobX, mobY + 0.5, mobZ)`,
// grants `minecraft:adventure/kill_mob_near_sculk_catalyst` ("It Spreads") to killer,
// and returns true (indicating the XP was consumed by the catalyst).
func (s *Server) TriggerSculkCatalystOnMobDeath(
	dim string,
	mobX, mobY, mobZ float64,
	xpReward int,
	killer *PlayerSession,
) bool {
	if s == nil || xpReward <= 0 {
		return false
	}
	s.syncSculkFromWorldCaches()
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}

	bx := int(math.Floor(mobX))
	by := int(math.Floor(mobY))
	bz := int(math.Floor(mobZ))
	maxR := int(SculkCatalystListenRadius)
	rSqInt := maxR * maxR
	minY := by - maxR
	if minY < world.MinY {
		minY = world.MinY
	}
	maxY := by + maxR
	if maxY >= world.MinY+world.WorldHeight {
		maxY = world.MinY + world.WorldHeight - 1
	}

	bestDist2 := math.MaxFloat64
	var found bool
	var catX, catY, catZ int

	for y := minY; y <= maxY; y++ {
		for z := bz - maxR; z <= bz+maxR; z++ {
			for x := bx - maxR; x <= bx+maxR; x++ {
				ibx, iby, ibz := x-bx, y-by, z-bz
				if ibx*ibx+iby*iby+ibz*ibz > rSqInt {
					continue
				}
				if !IsSculkCatalystBlock(cache.GetBlock(x, y, z)) {
					continue
				}
				cx := float64(x) + 0.5
				cy := float64(y) + 0.5
				cz := float64(z) + 0.5
				dx := cx - mobX
				dy := cy - mobY
				dz := cz - mobZ
				d2 := dx*dx + dy*dy + dz*dz
				if d2 < bestDist2 {
					bestDist2 = d2
					catX, catY, catZ = x, y, z
					found = true
				}
			}
		}
	}

	if !found {
		return false
	}

	// Activate catalyst `bloom = true` for `8` ticks (`SculkCatalystBlockEntity.bloom`).
	bloomState := SculkCatalystBlockState(true)
	if valid, lightChunks := cache.SetBlockWithLight(catX, catY, catZ, bloomState); valid {
		s.broadcastBlockAndLightUpdate(catX, catY, catZ, bloomState, lightChunks)
	} else {
		cache.SetBlock(catX, catY, catZ, bloomState)
	}

	// `BlockPos.containing(pos.relative(Direction.UP, 0.5))`:
	curX := int(math.Floor(mobX))
	curY := int(math.Floor(mobY + 0.5))
	curZ := int(math.Floor(mobZ))

	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, catX, catY, catZ)
	be := st.catalysts[key]
	if be == nil {
		be = &SculkCatalystBlockEntity{
			Dimension: normDim,
			X:         catX,
			Y:         catY,
			Z:         catZ,
		}
		st.catalysts[key] = be
	}
	be.BloomTicks = SculkCatalystBloomTicks
	be.Cursors = world.BuildSculkSpreaderCursors(be.Cursors, curX, curY, curZ, xpReward)
	beSnapshot := SculkCatalystBlockEntity{
		Dimension:  normDim,
		X:          catX,
		Y:          catY,
		Z:          catZ,
		BloomTicks: be.BloomTicks,
		Cursors:    append([]world.SculkChargeCursor(nil), be.Cursors...),
	}
	st.mu.Unlock()

	pushCatalystToWorldCache(cache, &beSnapshot)

	s.BroadcastDimensionChunk(normDim, int32(catX>>4), int32(catZ>>4), PlaySoundPacketID,
		EncodeSoundPacket(SoundSculkCatalystBloom, SoundSourceBlocks, float64(catX)+0.5, float64(catY)+0.5, float64(catZ)+0.5, 2.0, 1.0, 0))

	if killer != nil {
		s.TriggerKillMobNearSculkCatalyst(killer)
	}

	_ = s.SaveSculk()
	return true
}

// SpreadSculkCharge synchronously spreads `minecraft:sculk`, `minecraft:sculk_vein`,
// and (when charge >= 10) rare `minecraft:sculk_sensor` / `minecraft:sculk_shrieker`
// blocks around (originX, originY, originZ) in dim (standalone helper).
func (s *Server) SpreadSculkCharge(dim string, originX, originY, originZ, charge int, rng *rand.Rand) int {
	if s == nil || charge <= 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	converted, res := cache.SpreadSculkCatalystCharge(originX, originY, originZ, charge, rng)
	if len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
	}
	return converted
}

type lockedRandSource struct {
	mu  sync.Mutex
	src rand.Source
}

func newLockedRand(seed int64) *rand.Rand {
	return rand.New(&lockedRandSource{src: rand.NewSource(seed)})
}

func (l *lockedRandSource) Int63() int64 {
	l.mu.Lock()
	v := l.src.Int63()
	l.mu.Unlock()
	return v
}

func (l *lockedRandSource) Seed(seed int64) {
	l.mu.Lock()
	l.src.Seed(seed)
	l.mu.Unlock()
}

func (s *Server) tickSingleSculkCatalyst(k brewingKey) bool {
	cache := s.DimensionChunks(k.dim)
	if cache == nil {
		return false
	}
	bloom, ok := ParseSculkCatalystState(cache.GetBlock(k.x, k.y, k.z))
	if !ok {
		st := s.sculkState()
		st.mu.Lock()
		delete(st.catalysts, k)
		st.mu.Unlock()
		cache.DeleteWorldSculkCatalystState(k.x, k.y, k.z)
		return true
	}

	st := s.sculkState()
	st.mu.Lock()
	be := st.catalysts[k]
	if be == nil {
		st.mu.Unlock()
		return false
	}
	if be.rng == nil {
		be.rng = newLockedRand(int64(k.x)*341873128712 + int64(k.z)*132897987541 + int64(k.y) + 0x5DEECE66D)
	}
	rng := be.rng
	cursorsIn := make([]world.SculkChargeCursor, len(be.Cursors))
	for i := range be.Cursors {
		cursorsIn[i] = be.Cursors[i].Clone()
	}

	changed := false
	finishBloom := false
	if be.BloomTicks > 0 {
		be.BloomTicks--
		changed = true
		if be.BloomTicks <= 0 {
			be.BloomTicks = 0
			finishBloom = true
		}
	}
	st.mu.Unlock()

	// `SculkCatalystBlockEntity.serverTick` -> `spreader.updateCursors(level, pos, random, true)`:
	var spreadRes world.BlockUpdateResult
	var nextCursors []world.SculkChargeCursor
	if len(cursorsIn) > 0 {
		nextCursors, spreadRes = cache.UpdateSculkCatalystCursorsAt(k.x, k.y, k.z, cursorsIn, rng)
		changed = true
	}

	st.mu.Lock()
	be = st.catalysts[k]
	var beSnapshot SculkCatalystBlockEntity
	stillTracked := false
	if be != nil {
		if len(cursorsIn) > 0 {
			be.Cursors = nextCursors
		}
		// Register any newly grown sculk_sensor / sculk_shrieker block entities in serverSculkState!
		for _, chg := range spreadRes.Changes {
			if _, pw, _, cal, _, isSens := ParseSculkSensorState(chg.NewState); isSens {
				sk := makeBrewingKey(k.dim, chg.Pos.X, chg.Pos.Y, chg.Pos.Z)
				if _, exists := st.sensors[sk]; !exists {
					st.sensors[sk] = &SculkSensorBlockEntity{
						Dimension:  k.dim,
						X:          chg.Pos.X,
						Y:          chg.Pos.Y,
						Z:          chg.Pos.Z,
						Calibrated: cal,
						Phase:      SculkSensorPhaseInactive,
						Power:      pw,
						Listener:   world.NewVibrationSystemData(),
					}
				}
			} else if cs, _, _, isSh := ParseSculkShriekerState(chg.NewState); isSh {
				sk := makeBrewingKey(k.dim, chg.Pos.X, chg.Pos.Y, chg.Pos.Z)
				if _, exists := st.shriekers[sk]; !exists {
					st.shriekers[sk] = &SculkShriekerBlockEntity{
						Dimension: k.dim,
						X:         chg.Pos.X,
						Y:         chg.Pos.Y,
						Z:         chg.Pos.Z,
						CanSummon: cs,
						Listener:  world.NewVibrationSystemData(),
					}
				}
			}
		}
		beSnapshot = SculkCatalystBlockEntity{
			Dimension:  k.dim,
			X:          k.x,
			Y:          k.y,
			Z:          k.z,
			BloomTicks: be.BloomTicks,
			Cursors:    append([]world.SculkChargeCursor(nil), be.Cursors...),
		}
		stillTracked = true
	}
	st.mu.Unlock()

	if stillTracked && changed {
		pushCatalystToWorldCache(cache, &beSnapshot)
	}

	if len(spreadRes.Changes) > 0 {
		s.broadcastDimensionBlockChanges(k.dim, cache, spreadRes.Changes, spreadRes.LightChanged)
	}

	if finishBloom && bloom {
		idleState := SculkCatalystBlockState(false)
		if valid, lightChunks := cache.SetBlockWithLight(k.x, k.y, k.z, idleState); valid {
			s.broadcastBlockAndLightUpdate(k.x, k.y, k.z, idleState, lightChunks)
		} else {
			cache.SetBlock(k.x, k.y, k.z, idleState)
		}
	}
	return changed
}

// SaveSculkTrackerToPlayerCompound writes session's `warden_spawn_tracker`
// compound onto a playerdata root NBT compound.
func SaveSculkTrackerToPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	warn, cd, since := session.PlayerWardenTrackerSnapshot()
	if warn == 0 && cd == 0 && since == 0 {
		return
	}
	trackerComp := nbt.NewCompound().
		Set("warning_level", nbt.Int(warn)).
		Set("cooldown_ticks", nbt.Int(cd)).
		Set("ticks_since_last_warning", nbt.Int(since))
	root.Set("warden_spawn_tracker", trackerComp)
}

// LoadSculkTrackerFromPlayerCompound restores session's `warden_spawn_tracker`
// compound from a playerdata root NBT compound.
func LoadSculkTrackerFromPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	tag, ok := root.Get("warden_spawn_tracker")
	if !ok {
		return
	}
	comp, ok := tag.(*nbt.Compound)
	if !ok || comp == nil {
		return
	}
	var warn, cd, since int
	if t, ok := comp.Get("warning_level"); ok {
		if v, ok := t.(nbt.Int); ok {
			warn = int(v)
		}
	}
	if t, ok := comp.Get("cooldown_ticks"); ok {
		if v, ok := t.(nbt.Int); ok {
			cd = int(v)
		}
	}
	if t, ok := comp.Get("ticks_since_last_warning"); ok {
		if v, ok := t.(nbt.Int); ok {
			since = int(v)
		}
	}
	session.SetPlayerWardenTrackerState(warn, cd, since)
}

// --- Disk Sidecar & Chunk BlockEntity NBT Serialization ---

func (s *Server) sculkSidecarPath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "region", "sculk.nbt")
}

func (s *Server) ensureSculkLoadedLocked(st *serverSculkState) {
	if st.loadedDisk {
		return
	}
	st.loadedDisk = true
	path := s.sculkSidecarPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	_, parsedTag, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return
	}
	root, ok := parsedTag.(*nbt.Compound)
	if !ok || root == nil {
		return
	}

	if sensorsTag, ok := root.Get("sensors"); ok {
		for _, elem := range nbtListElems(sensorsTag) {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			be := decodeSculkSensorNBT(comp)
			if be.Listener.Selector.Candidate != nil && be.Listener.Selector.Tick > st.tickCounter {
				st.tickCounter = be.Listener.Selector.Tick
			}
			key := makeBrewingKey(be.Dimension, be.X, be.Y, be.Z)
			if _, exists := st.sensors[key]; !exists {
				st.sensors[key] = be
			}
		}
	}
	if shriekersTag, ok := root.Get("shriekers"); ok {
		for _, elem := range nbtListElems(shriekersTag) {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			be := decodeSculkShriekerNBT(comp)
			if be.Listener.Selector.Candidate != nil && be.Listener.Selector.Tick > st.tickCounter {
				st.tickCounter = be.Listener.Selector.Tick
			}
			key := makeBrewingKey(be.Dimension, be.X, be.Y, be.Z)
			if _, exists := st.shriekers[key]; !exists {
				st.shriekers[key] = be
			}
		}
	}
	if catalystsTag, ok := root.Get("catalysts"); ok {
		for _, elem := range nbtListElems(catalystsTag) {
			comp, ok := elem.(*nbt.Compound)
			if !ok || comp == nil {
				continue
			}
			be := decodeSculkCatalystNBT(comp)
			key := makeBrewingKey(be.Dimension, be.X, be.Y, be.Z)
			if _, exists := st.catalysts[key]; !exists {
				st.catalysts[key] = be
			}
		}
	}
}

func nbtListElems(tag nbt.Tag) []nbt.Tag {
	switch v := tag.(type) {
	case nbt.List:
		return v.Elems
	case *nbt.List:
		if v != nil {
			return v.Elems
		}
	}
	return nil
}

// LoadSculk reloads persisted sculk sensors, shriekers, and catalysts from disk.
func (s *Server) LoadSculk() error {
	if s == nil {
		return nil
	}
	st := s.sculkState()
	st.mu.Lock()
	st.loadedDisk = false
	s.ensureSculkLoadedLocked(st)
	var sensorsCopy []*SculkSensorBlockEntity
	for _, be := range st.sensors {
		if be != nil {
			s.syncSensorPendingFromListener(be, nil)
			cp := *be
			cp.Listener = be.Listener.Clone()
			sensorsCopy = append(sensorsCopy, &cp)
		}
	}
	st.mu.Unlock()
	for _, cp := range sensorsCopy {
		if cache := s.DimensionChunks(cp.Dimension); cache != nil {
			pushSensorToWorldCache(cache, cp)
		}
	}
	return nil
}

// SaveSculk persists all tracked sculk sensors, shriekers, and catalysts to
// `<WorldDir>/region/sculk.nbt`.
func (s *Server) SaveSculk() error {
	if s == nil {
		return nil
	}
	path := s.sculkSidecarPath()
	if path == "" {
		return nil
	}
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)

	var sensorElems []nbt.Tag
	for _, be := range st.sensors {
		if be == nil {
			continue
		}
		ensureSensorListenerSynced(be)
		if be.LastVibrationFrequency == 0 && be.Phase == SculkSensorPhaseInactive && be.Listener.IsIdle() {
			continue
		}
		sensorElems = append(sensorElems, encodeSculkSensorNBT(be))
	}

	var shriekerElems []nbt.Tag
	for _, be := range st.shriekers {
		if be == nil || (be.ShriekingTicks <= 0 && be.CooldownTicks <= 0 && be.WarningLevel == 0 && be.Listener.IsIdle()) {
			continue
		}
		shriekerElems = append(shriekerElems, encodeSculkShriekerNBT(be))
	}

	var catalystElems []nbt.Tag
	for _, be := range st.catalysts {
		if be == nil || (be.BloomTicks <= 0 && len(be.Cursors) == 0) {
			continue
		}
		catalystElems = append(catalystElems, encodeSculkCatalystNBT(be))
	}
	st.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	root := nbt.NewCompound().
		Set("sensors", nbt.List{ElemID: nbt.TagCompound, Elems: sensorElems}).
		Set("shriekers", nbt.List{ElemID: nbt.TagCompound, Elems: shriekerElems}).
		Set("catalysts", nbt.List{ElemID: nbt.TagCompound, Elems: catalystElems})

	data := nbt.MarshalNamed("", root)
	return writeFileAtomic(path, data, 0o644)
}

func encodeSculkSensorNBT(be *SculkSensorBlockEntity) *nbt.Compound {
	ensureSensorListenerSynced(be)
	c := world.EncodeSculkSensorBlockEntityNBT(be.Calibrated, be.X, be.Y, be.Z, be.LastVibrationFrequency, be.Listener)
	var calByte byte
	if be.Calibrated {
		calByte = 1
	}
	c.Set("dimension", nbt.String(be.Dimension)).
		Set("calibrated", nbt.Byte(calByte)).
		Set("phase", nbt.String(be.Phase)).
		Set("phase_ticks", nbt.Int(be.PhaseTicks)).
		Set("power", nbt.Int(be.Power))
	if be.Pending != nil {
		p := be.Pending
		var resByte byte
		if p.IsResonance {
			resByte = 1
		}
		c.Set("pending_event", nbt.String(p.Event)).
			Set("pending_freq", nbt.Int(p.Frequency)).
			Set("pending_ticks", nbt.Int(p.TicksRemaining)).
			Set("pending_dist", nbt.Double(p.Distance)).
			Set("pending_max_dist", nbt.Double(p.MaxDistance)).
			Set("pending_source_x", nbt.Double(p.SourceX)).
			Set("pending_source_y", nbt.Double(p.SourceY)).
			Set("pending_source_z", nbt.Double(p.SourceZ)).
			Set("pending_entity_id", nbt.Int(p.EntityID)).
			Set("pending_resonance", nbt.Byte(resByte))
	}
	return c
}

func decodeSculkSensorNBT(c *nbt.Compound) *SculkSensorBlockEntity {
	be := &SculkSensorBlockEntity{
		Dimension: world.DimensionOverworld,
		Phase:     SculkSensorPhaseInactive,
		Listener:  world.NewVibrationSystemData(),
	}
	if t, ok := c.Get("id"); ok {
		if v, ok := t.(nbt.String); ok && canonicalResourceName(string(v)) == "minecraft:calibrated_sculk_sensor" {
			be.Calibrated = true
		}
	}
	if t, ok := c.Get("dimension"); ok {
		if v, ok := t.(nbt.String); ok && string(v) != "" {
			be.Dimension = world.NormalizeDimension(string(v))
		}
	}
	if t, ok := c.Get("x"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.X = int(v)
		}
	}
	if t, ok := c.Get("y"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Y = int(v)
		}
	}
	if t, ok := c.Get("z"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Z = int(v)
		}
	}
	if t, ok := c.Get("calibrated"); ok {
		if v, ok := t.(nbt.Byte); ok {
			be.Calibrated = v != 0
		}
	}
	if t, ok := c.Get("phase"); ok {
		if v, ok := t.(nbt.String); ok && string(v) != "" {
			be.Phase = string(v)
		}
	}
	if t, ok := c.Get("phase_ticks"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.PhaseTicks = int(v)
		}
	}
	if t, ok := c.Get("power"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Power = int(v)
		}
	}
	if t, ok := c.Get("last_vibration_frequency"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.LastVibrationFrequency = int(v)
		}
	}
	if lTag, ok := c.Get("listener"); ok {
		if lComp, ok := lTag.(*nbt.Compound); ok {
			be.Listener = world.VibrationSystemDataFromNBT(lComp)
		}
	}
	if evTag, ok := c.Get("pending_event"); ok {
		if evStr, ok := evTag.(nbt.String); ok && string(evStr) != "" {
			p := &PendingVibration{
				Event: string(evStr),
			}
			if t, ok := c.Get("pending_freq"); ok {
				if v, ok := t.(nbt.Int); ok {
					p.Frequency = int(v)
				}
			}
			if t, ok := c.Get("pending_ticks"); ok {
				if v, ok := t.(nbt.Int); ok {
					p.TicksRemaining = int(v)
				}
			}
			if t, ok := c.Get("pending_dist"); ok {
				if v, ok := t.(nbt.Double); ok {
					p.Distance = float64(v)
				}
			}
			if t, ok := c.Get("pending_max_dist"); ok {
				if v, ok := t.(nbt.Double); ok {
					p.MaxDistance = float64(v)
				}
			}
			if t, ok := c.Get("pending_source_x"); ok {
				if v, ok := t.(nbt.Double); ok {
					p.SourceX = float64(v)
				}
			}
			if t, ok := c.Get("pending_source_y"); ok {
				if v, ok := t.(nbt.Double); ok {
					p.SourceY = float64(v)
				}
			}
			if t, ok := c.Get("pending_source_z"); ok {
				if v, ok := t.(nbt.Double); ok {
					p.SourceZ = float64(v)
				}
			}
			if t, ok := c.Get("pending_entity_id"); ok {
				if v, ok := t.(nbt.Int); ok {
					p.EntityID = int32(v)
				}
			}
			if t, ok := c.Get("pending_resonance"); ok {
				if v, ok := t.(nbt.Byte); ok {
					p.IsResonance = v != 0
				}
			}
			if p.TicksRemaining > 0 && p.Frequency > 0 {
				be.Pending = p
				ensureSensorListenerSynced(be)
				if be.Listener.Current != nil && p.EntityID != 0 {
					be.Listener.Current.SourceEntityID = p.EntityID
				}
			}
		}
	} else if !be.Listener.IsIdle() {
		maxR := SculkSensorRadius
		if be.Calibrated {
			maxR = CalibratedSculkSensorRadius
		}
		var src *world.VibrationInfoData
		var ticks int
		if be.Listener.Current != nil {
			src = be.Listener.Current
			ticks = be.Listener.TravelTimeInTicks
		} else if be.Listener.Selector.Candidate != nil {
			src = be.Listener.Selector.Candidate
			ticks = VibrationTravelTicks(float64(src.Distance))
		}
		if src != nil {
			be.Pending = &PendingVibration{
				Event:          src.GameEvent,
				Frequency:      VibrationFrequency(src.GameEvent),
				SourceX:        src.Pos[0],
				SourceY:        src.Pos[1],
				SourceZ:        src.Pos[2],
				Distance:       float64(src.Distance),
				MaxDistance:    maxR,
				TicksRemaining: ticks,
				EntityID:       src.SourceEntityID,
				IsResonance:    strings.HasPrefix(src.GameEvent, "minecraft:resonate_"),
			}
		}
	}
	return be
}

func encodeSculkShriekerNBT(be *SculkShriekerBlockEntity) *nbt.Compound {
	c := world.EncodeSculkShriekerBlockEntityNBT(be.X, be.Y, be.Z, be.WarningLevel, be.Listener)
	var csByte byte
	if be.CanSummon {
		csByte = 1
	}
	c.Set("dimension", nbt.String(be.Dimension)).
		Set("can_summon", nbt.Byte(csByte)).
		Set("shrieking_ticks", nbt.Int(be.ShriekingTicks)).
		Set("cooldown_ticks", nbt.Int(be.CooldownTicks))
	return c
}

func decodeSculkShriekerNBT(c *nbt.Compound) *SculkShriekerBlockEntity {
	be := &SculkShriekerBlockEntity{
		Dimension: world.DimensionOverworld,
		Listener:  world.NewVibrationSystemData(),
	}
	if t, ok := c.Get("dimension"); ok {
		if v, ok := t.(nbt.String); ok && string(v) != "" {
			be.Dimension = world.NormalizeDimension(string(v))
		}
	}
	if t, ok := c.Get("x"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.X = int(v)
		}
	}
	if t, ok := c.Get("y"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Y = int(v)
		}
	}
	if t, ok := c.Get("z"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Z = int(v)
		}
	}
	if t, ok := c.Get("warning_level"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.WarningLevel = int(v)
		}
	}
	if t, ok := c.Get("can_summon"); ok {
		if v, ok := t.(nbt.Byte); ok {
			be.CanSummon = v != 0
		}
	}
	if t, ok := c.Get("shrieking_ticks"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.ShriekingTicks = int(v)
		}
	}
	if t, ok := c.Get("cooldown_ticks"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.CooldownTicks = int(v)
		}
	}
	if lTag, ok := c.Get("listener"); ok {
		if lComp, ok := lTag.(*nbt.Compound); ok {
			be.Listener = world.VibrationSystemDataFromNBT(lComp)
		}
	}
	return be
}

func encodeSculkCatalystNBT(be *SculkCatalystBlockEntity) *nbt.Compound {
	c := world.EncodeSculkCatalystBlockEntityNBT(be.X, be.Y, be.Z, be.Cursors)
	c.Set("dimension", nbt.String(be.Dimension)).
		Set("bloom_ticks", nbt.Int(be.BloomTicks))
	return c
}

func decodeSculkCatalystNBT(c *nbt.Compound) *SculkCatalystBlockEntity {
	be := &SculkCatalystBlockEntity{
		Dimension: world.DimensionOverworld,
	}
	if t, ok := c.Get("dimension"); ok {
		if v, ok := t.(nbt.String); ok && string(v) != "" {
			be.Dimension = world.NormalizeDimension(string(v))
		}
	}
	if t, ok := c.Get("x"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.X = int(v)
		}
	}
	if t, ok := c.Get("y"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Y = int(v)
		}
	}
	if t, ok := c.Get("z"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.Z = int(v)
		}
	}
	if t, ok := c.Get("bloom_ticks"); ok {
		if v, ok := t.(nbt.Int); ok {
			be.BloomTicks = int(v)
		}
	}
	if curTag, ok := c.Get("cursors"); ok {
		for _, el := range nbtListElems(curTag) {
			if comp, ok := el.(*nbt.Compound); ok {
				if cur, valid := world.SculkChargeCursorFromNBT(comp); valid {
					be.Cursors = append(be.Cursors, cur)
				}
			}
		}
	}
	return be
}

// ChunkSculkBlockEntitiesNBT returns NBT compounds for all active sculk sensors,
// shriekers, and catalysts in chunk (cx, cz) of dim.
func (s *Server) ChunkSculkBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	s.syncSculkFromWorldCaches()
	normDim := world.NormalizeDimension(dim)
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	var out []*nbt.Compound
	for k, be := range st.sensors {
		if be == nil || k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, encodeSculkSensorNBT(be))
		}
	}
	for k, be := range st.shriekers {
		if be == nil || k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, encodeSculkShriekerNBT(be))
		}
	}
	for k, be := range st.catalysts {
		if be == nil || k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			out = append(out, encodeSculkCatalystNBT(be))
		}
	}
	st.mu.Unlock()
	return out
}

// UnloadChunkSculk removes all sculk block entities in chunk (cx, cz) of dim
// from runtime memory and returns their serialized NBT compounds.
func (s *Server) UnloadChunkSculk(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	s.syncSculkFromWorldCaches()
	normDim := world.NormalizeDimension(dim)
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	var out []*nbt.Compound
	for k, be := range st.sensors {
		if k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if be != nil {
				out = append(out, encodeSculkSensorNBT(be))
			}
			delete(st.sensors, k)
		}
	}
	for k, be := range st.shriekers {
		if k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if be != nil {
				out = append(out, encodeSculkShriekerNBT(be))
			}
			delete(st.shriekers, k)
		}
	}
	for k, be := range st.catalysts {
		if k.dim != normDim {
			continue
		}
		if int32(k.x>>4) == cx && int32(k.z>>4) == cz {
			if be != nil {
				out = append(out, encodeSculkCatalystNBT(be))
			}
			delete(st.catalysts, k)
		}
	}
	st.mu.Unlock()
	return out
}

// LoadChunkSculkBlockEntitiesNBT loads sculk sensor, shrieker, and catalyst
// block entities from a chunk's block_entities NBT list.
func (s *Server) LoadChunkSculkBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	count := 0
	var sensorsToPush []*SculkSensorBlockEntity
	var shriekersToPush []*SculkShriekerBlockEntity
	var catalystsToPush []*SculkCatalystBlockEntity
	for _, comp := range list {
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
		switch canonicalResourceName(string(idStr)) {
		case "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor":
			be := decodeSculkSensorNBT(comp)
			be.Dimension = normDim
			if be.Listener.Selector.Candidate != nil && be.Listener.Selector.Tick > st.tickCounter {
				st.tickCounter = be.Listener.Selector.Tick
			}
			s.syncSensorPendingFromListener(be, nil)
			key := makeBrewingKey(normDim, be.X, be.Y, be.Z)
			st.sensors[key] = be
			cp := *be
			cp.Listener = be.Listener.Clone()
			sensorsToPush = append(sensorsToPush, &cp)
			count++
		case "minecraft:sculk_shrieker":
			be := decodeSculkShriekerNBT(comp)
			be.Dimension = normDim
			if be.Listener.Selector.Candidate != nil && be.Listener.Selector.Tick > st.tickCounter {
				st.tickCounter = be.Listener.Selector.Tick
			}
			if be.Listener.Current != nil {
				be.TargetPlayer = s.resolveVibrationPlayer(be.Listener.Current, nil)
			}
			key := makeBrewingKey(normDim, be.X, be.Y, be.Z)
			st.shriekers[key] = be
			cp := *be
			cp.Listener = be.Listener.Clone()
			shriekersToPush = append(shriekersToPush, &cp)
			count++
		case "minecraft:sculk_catalyst":
			be := decodeSculkCatalystNBT(comp)
			be.Dimension = normDim
			key := makeBrewingKey(normDim, be.X, be.Y, be.Z)
			st.catalysts[key] = be
			cp := *be
			cp.Cursors = append([]world.SculkChargeCursor(nil), be.Cursors...)
			catalystsToPush = append(catalystsToPush, &cp)
			count++
		}
	}
	st.mu.Unlock()
	if cache != nil {
		for _, cp := range sensorsToPush {
			pushSensorToWorldCache(cache, cp)
		}
		for _, cp := range shriekersToPush {
			pushShriekerToWorldCache(cache, cp)
		}
		for _, cp := range catalystsToPush {
			pushCatalystToWorldCache(cache, cp)
		}
	}
	return count
}
