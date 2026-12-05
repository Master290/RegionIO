package server

import (
	"context"
	"math"
	"sync"
	"time"

	"regionio/internal/world"
)

// CheckBeaconPyramidLevel computes the valid pyramid level (0..4) beneath a
// beacon at (bx, by, bz) using getBlock(x, y, z).
// Layer k (1..4) at y = by - k must be a solid (2k+1)x(2k+1) square of beacon
// base blocks centered at (bx, bz):
//   - Level 1: 3x3 (9 blocks)
//   - Level 2: + 5x5 (25 blocks, 34 total)
//   - Level 3: + 7x7 (49 blocks, 83 total)
//   - Level 4: + 9x9 (81 blocks, 164 total)
func CheckBeaconPyramidLevel(getBlock func(x, y, z int) uint16, bx, by, bz int) int {
	if getBlock == nil {
		return 0
	}
	initBeaconLookupTables()
	levels := 0
	for layer := 1; layer <= BeaconMaxLevel; layer++ {
		py := by - layer
		if py < -64 {
			break
		}
		layerValid := true
		for x := bx - layer; x <= bx+layer && layerValid; x++ {
			for z := bz - layer; z <= bz+layer; z++ {
				if (beaconBlockMetaTable[getBlock(x, py, z)] & beaconMetaIsBase) == 0 {
					layerValid = false
					break
				}
			}
		}
		if !layerValid {
			break
		}
		levels = layer
	}
	return levels
}

func checkBeaconPyramidLevelCache(cache *world.Cache, bx, by, bz int) int {
	if cache == nil {
		return 0
	}
	initBeaconLookupTables()
	levels := 0
	for layer := 1; layer <= BeaconMaxLevel; layer++ {
		py := by - layer
		if py < -64 {
			break
		}
		layerValid := true
		for x := bx - layer; x <= bx+layer && layerValid; x++ {
			for z := bz - layer; z <= bz+layer; z++ {
				if (beaconBlockMetaTable[cache.GetBlock(x, py, z)] & beaconMetaIsBase) == 0 {
					layerValid = false
					break
				}
			}
		}
		if !layerValid {
			break
		}
		levels = layer
	}
	return levels
}

// CheckBeaconSkyAndBeam checks every block from y = by+1 up to maxY above
// (bx, by, bz) and builds the colored BeaconBeamSection slice. If any block
// obstructs the beam, clear is false and sections is nil.
func CheckBeaconSkyAndBeam(getBlock func(x, y, z int) uint16, bx, by, bz, maxY int) (clear bool, sections []BeaconBeamSection) {
	if getBlock == nil {
		return false, nil
	}
	initBeaconLookupTables()
	if maxY <= by {
		maxY = BeaconDefaultMaxBuild
	}
	white := [3]float32{1.0, 1.0, 1.0}
	sections = []BeaconBeamSection{{Color: white, Height: 1}}
	hasStained := false

	for y := by + 1; y <= maxY; y++ {
		st := getBlock(bx, y, bz)
		if st == world.StateAir {
			sections[len(sections)-1].Height++
			continue
		}
		meta := beaconBlockMetaTable[st]
		if (meta & beaconMetaIsPassable) == 0 {
			return false, nil
		}
		if colIdx := meta >> beaconMetaStainedOffset; colIdx != 0 {
			glassCol := beaconStainedColorLUT[colIdx]
			last := &sections[len(sections)-1]
			if !hasStained {
				hasStained = true
				if len(sections) == 1 && last.Color == white && last.Height == 1 && y == by+1 {
					last.Color = glassCol
				} else {
					sections = append(sections, BeaconBeamSection{Color: glassCol, Height: 1})
				}
			} else {
				blended := [3]float32{
					(last.Color[0] + glassCol[0]) * 0.5,
					(last.Color[1] + glassCol[1]) * 0.5,
					(last.Color[2] + glassCol[2]) * 0.5,
				}
				if math.Abs(float64(blended[0]-last.Color[0])) < 1e-4 &&
					math.Abs(float64(blended[1]-last.Color[1])) < 1e-4 &&
					math.Abs(float64(blended[2]-last.Color[2])) < 1e-4 {
					last.Height++
				} else {
					sections = append(sections, BeaconBeamSection{Color: blended, Height: 1})
				}
			}
		} else {
			sections[len(sections)-1].Height++
		}
	}
	return true, sections
}

func checkBeaconSkyAndBeamCache(cache *world.Cache, bx, by, bz, maxY int, dst []BeaconBeamSection) (clear bool, sections []BeaconBeamSection) {
	if cache == nil {
		return false, nil
	}
	initBeaconLookupTables()
	if maxY <= by {
		maxY = BeaconDefaultMaxBuild
	}
	white := [3]float32{1.0, 1.0, 1.0}
	sections = append(dst[:0], BeaconBeamSection{Color: white, Height: 1})
	hasStained := false

	for y := by + 1; y <= maxY; y++ {
		st := cache.GetBlock(bx, y, bz)
		if st == world.StateAir {
			sections[len(sections)-1].Height++
			continue
		}
		meta := beaconBlockMetaTable[st]
		if (meta & beaconMetaIsPassable) == 0 {
			return false, nil
		}
		if colIdx := meta >> beaconMetaStainedOffset; colIdx != 0 {
			glassCol := beaconStainedColorLUT[colIdx]
			last := &sections[len(sections)-1]
			if !hasStained {
				hasStained = true
				if len(sections) == 1 && last.Color == white && last.Height == 1 && y == by+1 {
					last.Color = glassCol
				} else {
					sections = append(sections, BeaconBeamSection{Color: glassCol, Height: 1})
				}
			} else {
				blended := [3]float32{
					(last.Color[0] + glassCol[0]) * 0.5,
					(last.Color[1] + glassCol[1]) * 0.5,
					(last.Color[2] + glassCol[2]) * 0.5,
				}
				if math.Abs(float64(blended[0]-last.Color[0])) < 1e-4 &&
					math.Abs(float64(blended[1]-last.Color[1])) < 1e-4 &&
					math.Abs(float64(blended[2]-last.Color[2])) < 1e-4 {
					last.Height++
				} else {
					sections = append(sections, BeaconBeamSection{Color: blended, Height: 1})
				}
			}
		} else {
			sections[len(sections)-1].Height++
		}
	}
	return true, sections
}

type beaconTickContext struct {
	removed  []beaconKey
	pulsed   []beaconKey
	beamBuf  []BeaconBeamSection
	sessions []*PlayerSession
}

func (ctx *beaconTickContext) reset() {
	ctx.removed = ctx.removed[:0]
	ctx.pulsed = ctx.pulsed[:0]
	ctx.beamBuf = ctx.beamBuf[:0]
	clear(ctx.sessions)
	ctx.sessions = ctx.sessions[:0]
}

var beaconTickCtxPool = sync.Pool{
	New: func() any {
		return &beaconTickContext{
			beamBuf: make([]BeaconBeamSection, 0, 8),
		}
	},
}

func acquireBeaconTickContext() *beaconTickContext {
	ctx := beaconTickCtxPool.Get().(*beaconTickContext)
	ctx.reset()
	return ctx
}

func releaseBeaconTickContext(ctx *beaconTickContext) {
	if ctx == nil {
		return
	}
	ctx.reset()
	beaconTickCtxPool.Put(ctx)
}

// UpdateBeaconAtInDim evaluates the pyramid level (1..4) and sky/beam clearance
// for the beacon at (x, y, z) in dim, triggers activate/deactivate sounds and
// construct_beacon / create_full_beacon advancements when transitioning levels,
// and returns the updated BeaconBlockEntity.
func (s *Server) UpdateBeaconAtInDim(dim string, x, y, z int, builder *PlayerSession) (BeaconBlockEntity, bool) {
	if s == nil {
		return BeaconBlockEntity{}, false
	}
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache == nil {
		return BeaconBlockEntity{}, false
	}

	var stackBeam [8]BeaconBeamSection
	pyramidLevel := checkBeaconPyramidLevelCache(cache, x, y, z)
	skyClear, beamSections := checkBeaconSkyAndBeamCache(cache, x, y, z, BeaconDefaultMaxBuild, stackBeam[:0])
	newLevels := 0
	if pyramidLevel > 0 && skyClear {
		newLevels = pyramidLevel
	} else {
		beamSections = nil
	}

	bs := s.beaconState()
	bs.mu.Lock()
	b := s.getOrCreateBeaconLocked(bs, normDim, x, y, z)
	if builder != nil {
		b.LastBuilder = builder
	}
	prevLevels := b.Levels
	sectionsChanged := !equalBeaconBeamSections(b.BeamSections, beamSections)
	b.Levels = newLevels
	if sectionsChanged {
		if len(beamSections) == 0 {
			b.BeamSections = nil
		} else {
			copied := make([]BeaconBeamSection, len(beamSections))
			copy(copied, beamSections)
			b.BeamSections = copied
		}
	}
	lastBuilder := b.LastBuilder
	cp := b.Clone()
	bs.mu.Unlock()

	if prevLevels <= 0 && newLevels > 0 {
		s.playBeaconSound(normDim, x, y, z, SoundBeaconActivate)
		s.notifyConstructBeaconAdvancement(normDim, x, y, z, newLevels, lastBuilder)
	} else if prevLevels > 0 && newLevels <= 0 {
		s.playBeaconSound(normDim, x, y, z, SoundBeaconDeactivate)
	} else if newLevels > prevLevels && newLevels > 0 {
		s.notifyConstructBeaconAdvancement(normDim, x, y, z, newLevels, lastBuilder)
	}

	if prevLevels != newLevels || sectionsChanged {
		_ = s.SaveBeacons()
		s.broadcastBeaconDataToViewers(normDim, x, y, z)
		s.BroadcastBeaconBlockEntityData(normDim, x, y, z)
	}
	return cp, prevLevels != newLevels || sectionsChanged
}

func equalBeaconBeamSections(a, b []BeaconBeamSection) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// UpdateBeaconAt evaluates the pyramid and sky/beam state for the Overworld
// beacon at (x, y, z).
func (s *Server) UpdateBeaconAt(x, y, z int, builder *PlayerSession) (BeaconBlockEntity, bool) {
	return s.UpdateBeaconAtInDim(world.DimensionOverworld, x, y, z, builder)
}

func (s *Server) notifyConstructBeaconAdvancement(dim string, bx, by, bz, level int, builder *PlayerSession) {
	if s == nil || level <= 0 {
		return
	}
	normDim := world.NormalizeDimension(dim)
	notified := make(map[*PlayerSession]bool)
	if builder != nil {
		s.TriggerConstructBeacon(builder, level)
		notified[builder] = true
	}

	// Vanilla BeaconBlockEntity triggers ConstructBeaconTrigger for all players
	// within a 10x10x10 box (inflate(10.0, 5.0, 10.0)) around the beacon.
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	cx := float64(bx) + 0.5
	cy := float64(by) + 0.5
	cz := float64(bz) + 0.5
	for _, sess := range sessions {
		if sess == nil || notified[sess] || sess.IsDead() {
			continue
		}
		if world.NormalizeDimension(sess.Dimension()) != normDim {
			continue
		}
		snap := sess.Snapshot()
		if math.Abs(snap.X-cx) <= 10.5 && math.Abs(snap.Y-cy) <= 5.5 && math.Abs(snap.Z-cz) <= 10.5 {
			s.TriggerConstructBeacon(sess, level)
			notified[sess] = true
		}
	}
}

func (s *Server) applyBeaconEffectsWithSessions(
	normDim string,
	bx, by, bz int,
	levels int,
	primaryEffect, secondaryEffect string,
	sessions []*PlayerSession,
) int {
	if s == nil || levels <= 0 || primaryEffect == "" || len(sessions) == 0 {
		return 0
	}
	if !IsValidBeaconPrimaryEffect(levels, primaryEffect) {
		return 0
	}

	radius := float64(levels*10 + 10)
	duration := int32((9 + levels*2) * 20)
	primaryAmp := int32(0)
	primCanon := fastBeaconEffectID(primaryEffect)
	secCanon := fastBeaconEffectID(secondaryEffect)
	if levels >= BeaconMaxLevel && secCanon == primCanon {
		primaryAmp = 1
	}
	hasSecondary := levels >= BeaconMaxLevel && secondaryEffect != "" && secCanon != primCanon &&
		IsValidBeaconSecondaryEffect(levels, primaryEffect, secondaryEffect)

	cx := float64(bx) + 0.5
	cy := float64(by) + 0.5
	cz := float64(bz) + 0.5
	affected := 0
	for _, sess := range sessions {
		if sess == nil || sess.IsDead() {
			continue
		}
		if fastNormalizeDim(sess.Dimension()) != normDim {
			continue
		}
		snap := sess.Snapshot()
		dx := math.Abs(snap.X - cx)
		dz := math.Abs(snap.Z - cz)
		dy := snap.Y - cy
		if dx > radius || dz > radius || dy < -radius || dy > radius+384.0 {
			continue
		}

		s.ApplyPlayerEffect(sess, StatusEffectInstance{
			ID:            primaryEffect,
			Amplifier:     primaryAmp,
			Duration:      duration,
			Ambient:       true,
			ShowParticles: true,
			ShowIcon:      true,
		})
		if hasSecondary {
			s.ApplyPlayerEffect(sess, StatusEffectInstance{
				ID:            secondaryEffect,
				Amplifier:     0,
				Duration:      duration,
				Ambient:       true,
				ShowParticles: true,
				ShowIcon:      true,
			})
		}
		affected++
	}
	return affected
}

// ApplyBeaconEffectsAtInDim applies the primary (and optional level-4 secondary)
// status effects of the beacon at (bx, by, bz) in dim to all non-dead players
// within its effect box (horizontal/downward radius = Levels*10 + 10, upward
// radius + 384), returning the number of players affected.
func (s *Server) ApplyBeaconEffectsAtInDim(dim string, bx, by, bz int) int {
	if s == nil {
		return 0
	}
	if !s.hasConnectedPlayers() {
		return 0
	}
	normDim := fastNormalizeDim(dim)
	bs := s.beaconState()
	bs.mu.Lock()
	s.ensureBeaconsLoadedLocked(bs)
	b := bs.beacons[beaconKey{dim: normDim, x: bx, y: by, z: bz}]
	if b == nil || b.Levels <= 0 || b.PrimaryEffect == "" {
		bs.mu.Unlock()
		return 0
	}
	levels := b.Levels
	primary := b.PrimaryEffect
	secondary := b.SecondaryEffect
	bDim := fastNormalizeDim(b.Dimension)
	bs.mu.Unlock()

	if !IsValidBeaconPrimaryEffect(levels, primary) {
		return 0
	}

	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return 0
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	return s.applyBeaconEffectsWithSessions(bDim, bx, by, bz, levels, primary, secondary, sessions)
}

// ApplyBeaconEffectsAt applies the Overworld beacon's effects at (bx, by, bz)
// to all players in range.
func (s *Server) ApplyBeaconEffectsAt(bx, by, bz int) int {
	return s.ApplyBeaconEffectsAtInDim(world.DimensionOverworld, bx, by, bz)
}

func (s *Server) pulseBeaconAtInDim(
	normDim string,
	cache *world.Cache,
	x, y, z int,
	beamBuf []BeaconBeamSection,
	hasSessions bool,
	sessions []*PlayerSession,
) (pulsed bool, outBeamBuf []BeaconBeamSection) {
	if cache == nil {
		return false, beamBuf
	}
	pyramidLevel := checkBeaconPyramidLevelCache(cache, x, y, z)
	skyClear, beamSections := checkBeaconSkyAndBeamCache(cache, x, y, z, BeaconDefaultMaxBuild, beamBuf[:0])
	if beamSections != nil {
		beamBuf = beamSections
	}
	newLevels := 0
	if pyramidLevel > 0 && skyClear {
		newLevels = pyramidLevel
	} else {
		beamSections = nil
	}

	bs := s.beaconState()
	bs.mu.Lock()
	b := s.getOrCreateBeaconLocked(bs, normDim, x, y, z)
	prevLevels := b.Levels
	sectionsChanged := !equalBeaconBeamSections(b.BeamSections, beamSections)
	b.Levels = newLevels
	if sectionsChanged {
		if len(beamSections) == 0 {
			b.BeamSections = nil
		} else {
			copied := make([]BeaconBeamSection, len(beamSections))
			copy(copied, beamSections)
			b.BeamSections = copied
		}
	}
	lastBuilder := b.LastBuilder
	primary := b.PrimaryEffect
	secondary := b.SecondaryEffect
	bs.mu.Unlock()

	if prevLevels <= 0 && newLevels > 0 {
		if hasSessions {
			s.playBeaconSoundWithSessions(normDim, x, y, z, SoundBeaconActivate, sessions)
		} else {
			s.playBeaconSound(normDim, x, y, z, SoundBeaconActivate)
		}
		s.notifyConstructBeaconAdvancement(normDim, x, y, z, newLevels, lastBuilder)
	} else if prevLevels > 0 && newLevels <= 0 {
		if hasSessions {
			s.playBeaconSoundWithSessions(normDim, x, y, z, SoundBeaconDeactivate, sessions)
		} else {
			s.playBeaconSound(normDim, x, y, z, SoundBeaconDeactivate)
		}
	} else if newLevels > prevLevels && newLevels > 0 {
		s.notifyConstructBeaconAdvancement(normDim, x, y, z, newLevels, lastBuilder)
	}

	changed := prevLevels != newLevels || sectionsChanged
	if changed {
		_ = s.SaveBeacons()
		s.broadcastBeaconDataToViewers(normDim, x, y, z)
		s.BroadcastBeaconBlockEntityData(normDim, x, y, z)
	}

	if newLevels > 0 {
		if hasSessions {
			if len(sessions) > 0 {
				s.playBeaconSoundWithSessions(normDim, x, y, z, SoundBeaconAmbient, sessions)
				s.applyBeaconEffectsWithSessions(normDim, x, y, z, newLevels, primary, secondary, sessions)
			}
		} else if s.hasConnectedPlayers() {
			s.playBeaconSound(normDim, x, y, z, SoundBeaconAmbient)
			s.ApplyBeaconEffectsAtInDim(normDim, x, y, z)
		}
		return true, beamBuf
	}
	return changed, beamBuf
}

// TickBeaconAtInDim advances the beacon at (x, y, z) in dim by one server tick.
// Every 80 ticks (BeaconTickInterval), it re-evaluates the pyramid & sky beam,
// plays the ambient sound when active, and applies beacon status effects to
// players in range.
func (s *Server) TickBeaconAtInDim(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	initBeaconLookupTables()
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache != nil {
		state := cache.GetBlock(x, y, z)
		if (beaconBlockMetaTable[state] & beaconMetaIsBeacon) == 0 {
			s.RemoveBeaconInDim(normDim, x, y, z)
			return false
		}
	}

	bs := s.beaconState()
	bs.mu.Lock()
	b := s.getOrCreateBeaconLocked(bs, normDim, x, y, z)
	b.TickCounter++
	shouldPulse := b.TickCounter >= BeaconTickInterval
	if shouldPulse {
		b.TickCounter = 0
	}
	bs.mu.Unlock()

	if !shouldPulse {
		return false
	}

	var stackBeam [8]BeaconBeamSection
	pulsed, _ := s.pulseBeaconAtInDim(normDim, cache, x, y, z, stackBeam[:0], false, nil)
	return pulsed
}

// TickBeaconAt advances the Overworld beacon at (x, y, z) by one server tick.
func (s *Server) TickBeaconAt(x, y, z int) bool {
	return s.TickBeaconAtInDim(world.DimensionOverworld, x, y, z)
}

// TickBeacons advances all tracked beacons by one server tick and returns the
// number of beacons that pulsed or changed state.
func (s *Server) TickBeacons() int {
	if s == nil {
		return 0
	}
	initBeaconLookupTables()
	bs := s.beaconState()
	ctx := acquireBeaconTickContext()
	defer releaseBeaconTickContext(ctx)

	bs.mu.Lock()
	if !bs.loaded {
		s.ensureBeaconsLoadedLocked(bs)
	}
	if len(bs.beacons) == 0 {
		bs.mu.Unlock()
		return 0
	}
	if bs.cachedGen != bs.entriesGen || len(bs.cachedEntries) != len(bs.beacons) {
		bs.rebuildCachedEntriesLocked()
	}

	lastDim := ""
	var lastCache *world.Cache
	for _, entry := range bs.cachedEntries {
		b := entry.b
		if b == nil {
			continue
		}
		k := entry.key
		if k.dim != lastDim {
			lastDim = k.dim
			lastCache = s.fastDimensionChunks(lastDim)
		}
		if lastCache != nil {
			state := lastCache.GetBlock(k.x, k.y, k.z)
			if (beaconBlockMetaTable[state] & beaconMetaIsBeacon) == 0 {
				ctx.removed = append(ctx.removed, k)
				continue
			}
		}
		b.TickCounter++
		if b.TickCounter >= BeaconTickInterval {
			b.TickCounter = 0
			ctx.pulsed = append(ctx.pulsed, k)
		}
	}
	bs.mu.Unlock()

	if len(ctx.removed) == 0 && len(ctx.pulsed) == 0 {
		return 0
	}

	for _, k := range ctx.removed {
		s.RemoveBeaconInDim(k.dim, k.x, k.y, k.z)
	}

	if len(ctx.pulsed) == 0 {
		return 0
	}

	if s.hasConnectedPlayers() {
		s.playersMu.RLock()
		for _, sess := range s.players {
			ctx.sessions = append(ctx.sessions, sess)
		}
		s.playersMu.RUnlock()
	}

	pulsed := 0
	lastDim = ""
	lastCache = nil
	for _, k := range ctx.pulsed {
		if k.dim != lastDim {
			lastDim = k.dim
			lastCache = s.fastDimensionChunks(lastDim)
		}
		var ok bool
		ok, ctx.beamBuf = s.pulseBeaconAtInDim(k.dim, lastCache, k.x, k.y, k.z, ctx.beamBuf, true, ctx.sessions)
		if ok {
			pulsed++
		}
	}
	return pulsed
}

// StartBeaconTicker runs a 20 TPS (50ms) background goroutine ticking all
// beacons until ctx is cancelled or the server stops, then saves beacon state.
func (s *Server) StartBeaconTicker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s == nil {
		close(done)
		return done
	}
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	go func() {
		defer close(done)
		select {
		case <-ctxDone:
			if !s.closed.Load() {
				_ = s.SaveBeacons()
			}
			return
		case <-stopCh:
			if !s.closed.Load() {
				_ = s.SaveBeacons()
			}
			return
		default:
		}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctxDone:
				if !s.closed.Load() {
					_ = s.SaveBeacons()
				}
				return
			case <-stopCh:
				if !s.closed.Load() {
					_ = s.SaveBeacons()
				}
				return
			case <-ticker.C:
				if s.closed.Load() {
					return
				}
				s.TickBeacons()
			}
		}
	}()
	return done
}
