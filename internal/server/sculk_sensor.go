package server

import (
	"math"
	"sync"

	"regionio/internal/world"
)

// SculkSensorComparatorSignalAt returns the vanilla 26.1.2 comparator output
// (`SculkSensorBlock.getAnalogOutputSignal`) at (x, y, z) in dim:
// `last_vibration_frequency` (`1..15`) ONLY when `sculk_sensor_phase == "active"`,
// and `0` during `"cooldown"` or `"inactive"`.
func (s *Server) SculkSensorComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	normDim := normalizeSculkDim(dim)
	cache := s.sculkDimensionCache(normDim)
	if cache != nil {
		phase, _, _, _, _, ok := ParseSculkSensorState(cache.GetBlock(x, y, z))
		if !ok || phase != SculkSensorPhaseActive {
			return 0
		}
	}
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	be := st.sensors[makeBrewingKey(normDim, x, y, z)]
	freq := 0
	if be != nil {
		if cache == nil && be.Phase != SculkSensorPhaseActive {
			st.mu.Unlock()
			return 0
		}
		freq = be.LastVibrationFrequency
	}
	st.mu.Unlock()
	if freq == 0 && cache != nil {
		return cache.SculkSensorComparatorSignalAt(x, y, z)
	}
	if freq < 0 {
		return 0
	}
	if freq > world.MaxRedstonePower {
		return world.MaxRedstonePower
	}
	return freq
}

// SculkSensorLastFrequency returns the persisted `last_vibration_frequency` (0..15)
// stored in the sculk sensor block entity at (x, y, z) in dim across all phases.
func (s *Server) SculkSensorLastFrequency(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	normDim := normalizeSculkDim(dim)
	cache := s.sculkDimensionCache(normDim)
	if cache != nil && !IsSculkSensorBlock(cache.GetBlock(x, y, z)) {
		return 0
	}
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	be := st.sensors[makeBrewingKey(normDim, x, y, z)]
	freq := 0
	if be != nil {
		freq = be.LastVibrationFrequency
	}
	st.mu.Unlock()
	if freq == 0 && cache != nil {
		if ws, ok := cache.GetWorldSculkSensorState(x, y, z); ok {
			freq = ws.LastVibrationFrequency
		}
	}
	if freq < 0 {
		return 0
	}
	if freq > world.MaxRedstonePower {
		return world.MaxRedstonePower
	}
	return freq
}

// SetSculkSensorLastFrequency sets the `last_vibration_frequency` (0..15) of the
// sculk sensor at (x, y, z) in dim and updates adjacent comparators.
func (s *Server) SetSculkSensorLastFrequency(dim string, x, y, z, freq int) {
	if s == nil {
		return
	}
	s.syncSculkFromWorldCaches()
	if freq < 0 {
		freq = 0
	} else if freq > 15 {
		freq = 15
	}
	normDim := normalizeSculkDim(dim)
	cache := s.sculkDimensionCache(normDim)

	phase := SculkSensorPhaseInactive
	power := 0
	calibrated := false
	if cache != nil {
		if ph, pw, _, cal, _, ok := ParseSculkSensorState(cache.GetBlock(x, y, z)); ok {
			phase = ph
			power = pw
			calibrated = cal
		}
	}

	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, x, y, z)
	be := st.sensors[key]
	if be == nil {
		be = &SculkSensorBlockEntity{
			Dimension:  normDim,
			X:          x,
			Y:          y,
			Z:          z,
			Calibrated: calibrated,
			Phase:      phase,
			Power:      power,
			Listener:   world.NewVibrationSystemData(),
		}
		st.sensors[key] = be
	}
	be.LastVibrationFrequency = freq
	ws := world.WorldSculkSensorState{
		X:                      be.X,
		Y:                      be.Y,
		Z:                      be.Z,
		Calibrated:             be.Calibrated,
		LastVibrationFrequency: be.LastVibrationFrequency,
		PhaseTicks:             be.PhaseTicks,
		Listener:               be.Listener.Clone(),
	}
	st.mu.Unlock()

	if cache != nil {
		cache.SetWorldSculkSensorState(ws)
		res := cache.UpdateComparatorsAround(x, y, z)
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
		}
	}
	_ = s.SaveSculk()
}

// --- Game Event Emission & Vibration System ---

// isSneakIgnoredVibrationEvent matches `#minecraft:ignore_vibrations_sneaking` in 26.1.2.jar:
// hit_ground, projectile_shoot, step, swim, item_interact_start, item_interact_finish.
func isSneakIgnoredVibrationEvent(canonicalEvent string) bool {
	switch canonicalEvent {
	case GameEventStep, GameEventSwim, GameEventHitGround,
		GameEventProjectileShoot, GameEventItemInteractStart, GameEventItemInteractFinish:
		return true
	default:
		return false
	}
}

// EmitGameEvent dispatches a vanilla 26.1.2 game event at (x, y, z) in dim.
// It evaluates `#minecraft:vibrations` / `#minecraft:shrieker_can_listen` /
// `#minecraft:warden_can_listen`, `#minecraft:dampens_vibrations`,
// `#minecraft:ignore_vibrations_sneaking` (granting `minecraft:adventure/avoid_vibration`),
// integer `BlockPos.distSqr <= radius^2` listener range, `#minecraft:occludes_vibration_signals`
// 6-ray wool occlusion, calibrated sculk sensor `getBackSignal` filtering, and
// `VibrationSelector` same-tick candidate selection.
func (s *Server) EmitGameEvent(dim string, event string, x, y, z float64, source VibrationSource) int {
	return s.emitGameEventInternal(dim, event, x, y, z, source, nil)
}

type sculkSensorCand struct {
	x, y, z         int
	calibrated      bool
	phase           string
	power           int
	dist32          float32
	woolMode        uint8
	needFallbackOcc bool
}

type sculkShriekerCand struct {
	x, y, z         int
	canSummon       bool
	dist32          float32
	woolMode        uint8
	needFallbackOcc bool
}

type sculkEmitScratch struct {
	sensorCands      []sculkSensorCand
	sensorNeedCheck  []sculkSensorCand
	shriekerCands    []sculkShriekerCand
	shriekerNeedOcc  []sculkShriekerCand
	updatedSensors   []world.WorldSculkSensorState
	updatedShriekers []world.WorldSculkShriekerState
}

var sculkEmitScratchPool = sync.Pool{
	New: func() any {
		return &sculkEmitScratch{
			sensorCands:      make([]sculkSensorCand, 0, 64),
			sensorNeedCheck:  make([]sculkSensorCand, 0, 64),
			shriekerCands:    make([]sculkShriekerCand, 0, 16),
			shriekerNeedOcc:  make([]sculkShriekerCand, 0, 16),
			updatedSensors:   make([]world.WorldSculkSensorState, 0, 64),
			updatedShriekers: make([]world.WorldSculkShriekerState, 0, 16),
		}
	},
}

func getSculkEmitScratch() *sculkEmitScratch {
	sc := sculkEmitScratchPool.Get().(*sculkEmitScratch)
	sc.sensorCands = sc.sensorCands[:0]
	sc.sensorNeedCheck = sc.sensorNeedCheck[:0]
	sc.shriekerCands = sc.shriekerCands[:0]
	sc.shriekerNeedOcc = sc.shriekerNeedOcc[:0]
	sc.updatedSensors = sc.updatedSensors[:0]
	sc.updatedShriekers = sc.updatedShriekers[:0]
	return sc
}

func putSculkEmitScratch(sc *sculkEmitScratch) {
	if sc == nil {
		return
	}
	clear(sc.sensorCands)
	clear(sc.sensorNeedCheck)
	clear(sc.updatedSensors)
	clear(sc.updatedShriekers)
	if cap(sc.sensorCands) <= 1024 && cap(sc.updatedSensors) <= 1024 {
		sc.sensorCands = sc.sensorCands[:0]
		sc.sensorNeedCheck = sc.sensorNeedCheck[:0]
		sc.shriekerCands = sc.shriekerCands[:0]
		sc.shriekerNeedOcc = sc.shriekerNeedOcc[:0]
		sc.updatedSensors = sc.updatedSensors[:0]
		sc.updatedShriekers = sc.updatedShriekers[:0]
		sculkEmitScratchPool.Put(sc)
	}
}

const (
	woolBoxNone     uint8 = 0
	woolBoxBitset   uint8 = 1
	woolBoxFallback uint8 = 2
)

var sculkOcclusionDirs = [6][3]int{
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
	{-1, 0, 0},
	{1, 0, 0},
}

type sculkSectionGrid struct {
	minCX, maxCX   int32
	minCZ, maxCZ   int32
	minSec, maxSec int
	grid           [3][3][3]*sculkSectionSnapshot
}

func clampAxisDist(p, lo, hi int) int {
	if p < lo {
		return lo - p
	}
	if p > hi {
		return p - hi
	}
	return 0
}

func scanSculkSection(cache *world.Cache, cx int32, secIdx int, cz int32, forceHasWool bool) *sculkSectionSnapshot {
	initSculkFastTables()
	baseX := int(cx) << 4
	baseY := world.MinY + (secIdx << 4)
	baseZ := int(cz) << 4
	var (
		sensors   []indexedSculkSensor
		shriekers []indexedSculkShrieker
		woolBits  *[64]uint64
		hasWool   = forceHasWool
		wMinX     = uint8(15)
		wMaxX     = uint8(0)
		wMinY     = uint8(15)
		wMaxY     = uint8(0)
		wMinZ     = uint8(15)
		wMaxZ     = uint8(0)
	)
	for ly := 0; ly < 16; ly++ {
		y := baseY + ly
		yBit := ly << 8
		for lz := 0; lz < 16; lz++ {
			z := baseZ + lz
			yzBit := yBit | (lz << 4)
			for lx := 0; lx < 16; lx++ {
				x := baseX + lx
				bState := cache.GetBlock(x, y, z)
				if bState == world.StateAir {
					continue
				}
				meta := sculkBlockMetaTable[bState]
				switch meta & sculkMetaKindMask {
				case sculkMetaKindSensor:
					sensors = append(sensors, indexedSculkSensor{
						x:          x,
						y:          y,
						z:          z,
						calibrated: (meta & (1 << 7)) != 0,
						phase:      sculkPhaseNames[(meta>>4)&3],
						power:      int(meta & 0xF),
					})
				case sculkMetaKindShrieker:
					shriekers = append(shriekers, indexedSculkShrieker{
						x:         x,
						y:         y,
						z:         z,
						canSummon: (meta & 1) != 0,
						shrieking: (meta & 2) != 0,
					})
				case sculkMetaKindWool:
					if (meta & sculkMetaWoolBit) != 0 {
						hasWool = true
						if !forceHasWool {
							if woolBits == nil {
								woolBits = new([64]uint64)
							}
							idx := yzBit | lx
							woolBits[idx>>6] |= 1 << (uint(idx) & 63)
							ux, uy, uz := uint8(lx), uint8(ly), uint8(lz)
							if ux < wMinX {
								wMinX = ux
							}
							if ux > wMaxX {
								wMaxX = ux
							}
							if uy < wMinY {
								wMinY = uy
							}
							if uy > wMaxY {
								wMaxY = uy
							}
							if uz < wMinZ {
								wMinZ = uz
							}
							if uz > wMaxZ {
								wMaxZ = uz
							}
						}
					}
				}
			}
		}
	}
	if len(sensors) == 0 && len(shriekers) == 0 && !hasWool {
		return emptySculkSectionSnapshot
	}
	return &sculkSectionSnapshot{
		sensors:   sensors,
		shriekers: shriekers,
		woolBits:  woolBits,
		woolMinX:  wMinX,
		woolMaxX:  wMaxX,
		woolMinY:  wMinY,
		woolMaxY:  wMaxY,
		woolMinZ:  wMinZ,
		woolMaxZ:  wMaxZ,
		hasWool:   hasWool,
	}
}

func loadSculkSectionGrid(st *serverSculkState, normDim string, cache *world.Cache, bx, by, bz, maxR int) sculkSectionGrid {
	minY := by - maxR
	if minY < world.MinY {
		minY = world.MinY
	}
	maxY := by + maxR
	if maxY >= world.MinY+world.WorldHeight {
		maxY = world.MinY + world.WorldHeight - 1
	}
	g := sculkSectionGrid{
		minCX:  int32((bx - maxR) >> 4),
		maxCX:  int32((bx + maxR) >> 4),
		minCZ:  int32((bz - maxR) >> 4),
		maxCZ:  int32((bz + maxR) >> 4),
		minSec: (minY - world.MinY) >> 4,
		maxSec: (maxY - world.MinY) >> 4,
	}
	rSq := maxR * maxR

	for cx := g.minCX; cx <= g.maxCX; cx++ {
		cxIdx := int(cx - g.minCX)
		dx := clampAxisDist(bx, int(cx)<<4, (int(cx)<<4)+15)
		dx2 := dx * dx
		if dx2 > rSq {
			continue
		}
		for cz := g.minCZ; cz <= g.maxCZ; cz++ {
			czIdx := int(cz - g.minCZ)
			dz := clampAxisDist(bz, int(cz)<<4, (int(cz)<<4)+15)
			dxz2 := dx2 + dz*dz
			if dxz2 > rSq {
				continue
			}
			var needMask uint8
			for sec := g.minSec; sec <= g.maxSec; sec++ {
				secBaseY := world.MinY + (sec << 4)
				dy := clampAxisDist(by, secBaseY, secBaseY+15)
				if dxz2+dy*dy <= rSq {
					needMask |= 1 << uint(sec-g.minSec)
				}
			}
			if needMask == 0 {
				continue
			}

			ck := sculkChunkKey{dim: normDim, cx: cx, cz: cz}
			fBefore := cache.Frame(cx, cz)
			if len(fBefore) > 0 {
				st.chunkIndexMu.RLock()
				entry := st.chunkIndex[ck]
				if entry != nil && len(entry.frame) > 0 && &entry.frame[0] == &fBefore[0] {
					for sec := g.minSec; sec <= g.maxSec; sec++ {
						bit := uint8(1 << uint(sec-g.minSec))
						if needMask&bit == 0 {
							continue
						}
						if snap := entry.sections[sec]; snap != nil {
							g.grid[cxIdx][sec-g.minSec][czIdx] = snap
							needMask &^= bit
						}
					}
				}
				st.chunkIndexMu.RUnlock()
				if needMask == 0 {
					continue
				}
			}

			var scanned [3]*sculkSectionSnapshot
			scannedMask := needMask
			for sec := g.minSec; sec <= g.maxSec; sec++ {
				bit := uint8(1 << uint(sec-g.minSec))
				if needMask&bit == 0 {
					continue
				}
				snap := scanSculkSection(cache, cx, sec, cz, len(fBefore) == 0)
				g.grid[cxIdx][sec-g.minSec][czIdx] = snap
				scanned[sec-g.minSec] = snap
			}

			if len(fBefore) > 0 {
				fAfter := cache.Frame(cx, cz)
				if len(fAfter) > 0 && &fBefore[0] == &fAfter[0] {
					st.chunkIndexMu.Lock()
					if st.chunkIndex == nil {
						st.chunkIndex = make(map[sculkChunkKey]*sculkChunkSections, 16)
					} else if len(st.chunkIndex) > 1024 {
						clear(st.chunkIndex)
					}
					cur := st.chunkIndex[ck]
					if cur == nil || len(cur.frame) == 0 || &cur.frame[0] != &fAfter[0] {
						cur = &sculkChunkSections{frame: fAfter}
						st.chunkIndex[ck] = cur
					}
					for sec := g.minSec; sec <= g.maxSec; sec++ {
						bit := uint8(1 << uint(sec-g.minSec))
						if scannedMask&bit != 0 {
							cur.sections[sec] = scanned[sec-g.minSec]
						}
					}
					st.chunkIndexMu.Unlock()
				}
			}
		}
	}
	return g
}

func (g *sculkSectionGrid) classifyWoolInBox(bx, by, bz, sx, sy, sz int) uint8 {
	x0, x1 := bx, sx
	if x0 > x1 {
		x0, x1 = x1, x0
	}
	y0, y1 := by, sy
	if y0 > y1 {
		y0, y1 = y1, y0
	}
	z0, z1 := bz, sz
	if z0 > z1 {
		z0, z1 = z1, z0
	}
	cx0, cx1 := int32(x0>>4), int32(x1>>4)
	sec0, sec1 := (y0-world.MinY)>>4, (y1-world.MinY)>>4
	cz0, cz1 := int32(z0>>4), int32(z1>>4)
	if cx0 < g.minCX || cx1 > g.maxCX || sec0 < g.minSec || sec1 > g.maxSec || cz0 < g.minCZ || cz1 > g.maxCZ {
		return woolBoxFallback
	}
	mode := woolBoxNone
	for cx := cx0; cx <= cx1; cx++ {
		cxIdx := int(cx - g.minCX)
		secBaseX := int(cx) << 4
		for sec := sec0; sec <= sec1; sec++ {
			sIdx := sec - g.minSec
			secBaseY := world.MinY + (sec << 4)
			for cz := cz0; cz <= cz1; cz++ {
				snap := g.grid[cxIdx][sIdx][int(cz-g.minCZ)]
				if snap == nil {
					return woolBoxFallback
				}
				if !snap.hasWool {
					continue
				}
				if snap.woolBits == nil {
					return woolBoxFallback
				}
				secBaseZ := int(cz) << 4
				if x1 < secBaseX+int(snap.woolMinX) || x0 > secBaseX+int(snap.woolMaxX) ||
					y1 < secBaseY+int(snap.woolMinY) || y0 > secBaseY+int(snap.woolMaxY) ||
					z1 < secBaseZ+int(snap.woolMinZ) || z0 > secBaseZ+int(snap.woolMaxZ) {
					continue
				}
				mode = woolBoxBitset
			}
		}
	}
	return mode
}

func (g *sculkSectionGrid) isWoolBit(vx, vy, vz int) bool {
	cxIdx := int(int32(vx>>4) - g.minCX)
	sIdx := ((vy - world.MinY) >> 4) - g.minSec
	czIdx := int(int32(vz>>4) - g.minCZ)
	if uint(cxIdx) >= 3 || uint(sIdx) >= 3 || uint(czIdx) >= 3 {
		return false
	}
	snap := g.grid[cxIdx][sIdx][czIdx]
	if snap == nil || snap.woolBits == nil {
		return false
	}
	idx := ((vy & 15) << 8) | ((vz & 15) << 4) | (vx & 15)
	return (snap.woolBits[idx>>6] & (1 << (uint(idx) & 63))) != 0
}

func (g *sculkSectionGrid) isRayWoolOccluded(fx, fy, fz, tx, ty, tz float64) bool {
	if fx == tx && fy == ty && fz == tz {
		return false
	}
	const eps = -1.0e-7
	endX := tx + eps*(fx-tx)
	endY := ty + eps*(fy-ty)
	endZ := tz + eps*(fz-tz)
	startX := fx + eps*(tx-fx)
	startY := fy + eps*(ty-fy)
	startZ := fz + eps*(tz-fz)

	bx := int(math.Floor(startX))
	by := int(math.Floor(startY))
	bz := int(math.Floor(startZ))
	if g.isWoolBit(bx, by, bz) {
		return true
	}

	dx := endX - startX
	dy := endY - startY
	dz := endZ - startZ
	var sx, sy, sz int
	if dx > 0 {
		sx = 1
	} else if dx < 0 {
		sx = -1
	}
	if dy > 0 {
		sy = 1
	} else if dy < 0 {
		sy = -1
	}
	if dz > 0 {
		sz = 1
	} else if dz < 0 {
		sz = -1
	}

	tDeltaX := math.MaxFloat64
	if sx != 0 {
		tDeltaX = float64(sx) / dx
	}
	tDeltaY := math.MaxFloat64
	if sy != 0 {
		tDeltaY = float64(sy) / dy
	}
	tDeltaZ := math.MaxFloat64
	if sz != 0 {
		tDeltaZ = float64(sz) / dz
	}

	var tMaxX, tMaxY, tMaxZ float64
	if sx > 0 {
		tMaxX = tDeltaX * (1.0 - (startX - math.Floor(startX)))
	} else {
		tMaxX = tDeltaX * (startX - math.Floor(startX))
	}
	if sy > 0 {
		tMaxY = tDeltaY * (1.0 - (startY - math.Floor(startY)))
	} else {
		tMaxY = tDeltaY * (startY - math.Floor(startY))
	}
	if sz > 0 {
		tMaxZ = tDeltaZ * (1.0 - (startZ - math.Floor(startZ)))
	} else {
		tMaxZ = tDeltaZ * (startZ - math.Floor(startZ))
	}

	for tMaxX <= 1.0 || tMaxY <= 1.0 || tMaxZ <= 1.0 {
		if tMaxX < tMaxY {
			if tMaxX < tMaxZ {
				bx += sx
				tMaxX += tDeltaX
			} else {
				bz += sz
				tMaxZ += tDeltaZ
			}
		} else if tMaxY < tMaxZ {
			by += sy
			tMaxY += tDeltaY
		} else {
			bz += sz
			tMaxZ += tDeltaZ
		}
		if g.isWoolBit(bx, by, bz) {
			return true
		}
	}
	return false
}

// isOccludedFast mirrors `world.IsVibrationOccluded` bit-for-bit using the cached
// section wool bitsets in g (zero cache locks, zero allocations).
func (g *sculkSectionGrid) isOccludedFast(srcX, srcY, srcZ, dstX, dstY, dstZ float64) bool {
	fromX := math.Floor(srcX) + 0.5
	fromY := math.Floor(srcY) + 0.5
	fromZ := math.Floor(srcZ) + 0.5
	toX := math.Floor(dstX) + 0.5
	toY := math.Floor(dstY) + 0.5
	toZ := math.Floor(dstZ) + 0.5

	nudge := float64(float32(1.0e-5))
	for _, dir := range sculkOcclusionDirs {
		nx := fromX + float64(dir[0])*nudge
		ny := fromY + float64(dir[1])*nudge
		nz := fromZ + float64(dir[2])*nudge
		if !g.isRayWoolOccluded(nx, ny, nz, toX, toY, toZ) {
			return false
		}
	}
	return true
}

func selectorCanAccept(sel world.VibrationSelectorData, dist32 float32, freq int, currentTick int64) bool {
	if sel.Candidate == nil {
		return true
	}
	if currentTick != sel.Tick {
		return false
	}
	if dist32 < sel.Candidate.Distance {
		return true
	}
	if dist32 > sel.Candidate.Distance {
		return false
	}
	return freq > VibrationFrequency(sel.Candidate.GameEvent)
}

func (s *Server) emitGameEventInternal(
	dim string,
	event string,
	x, y, z float64,
	source VibrationSource,
	excludeSensor *brewingKey,
) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	st := s.sculkState()
	if !st.wardenHooksReady.Load() {
		s.EnsureWardenSummonHook()
	}

	srcID := source.EntityID
	if srcID == 0 && source.Player != nil {
		srcID = source.Player.EntityID
	} else if source.Player == nil && srcID != 0 {
		source.Player = s.playerByEntityID(srcID)
	}
	hasWardens := s.hasAnyActiveWardens()
	if srcID != 0 && hasWardens && s.IsWardenEntity(srcID) {
		return 0
	}

	var srcUUID [16]byte
	var hasSrcUUID bool
	if source.Player != nil {
		srcUUID = source.Player.Profile.UUID
		hasSrcUUID = true
	} else if srcID != 0 && s.entities != nil {
		if ent := s.entities.Get(srcID); ent != nil && ent.UUID != ([16]byte{}) {
			srcUUID = ent.UUID
			hasSrcUUID = true
		}
	}

	canonicalEv := canonicalGameEvent(event)
	freq := VibrationFrequency(canonicalEv)
	isTendrilsClicking := canonicalEv == GameEventSculkSensorTendrilsClicking
	isShriek := canonicalEv == GameEventShriek
	normDim := normalizeSculkDim(dim)

	if freq <= 0 && !isTendrilsClicking {
		if excludeSensor == nil && isShriek && hasWardens {
			s.NotifyWardensOfVibration(VibrationEvent{
				Dimension:      normDim,
				Type:           canonicalEv,
				X:              x,
				Y:              y,
				Z:              z,
				SourceEntityID: srcID,
				Player:         source.Player,
				Sneaking:       source.Sneaking,
				BlockOrItemID:  source.BlockOrItemID,
			})
		}
		return 0
	}

	cache := s.sculkDimensionCache(normDim)
	if cache == nil {
		return 0
	}

	// 1. Check `#minecraft:dampens_vibrations` (wool blocks & wool carpets):
	//    - Affected block state in `block_place`, `block_destroy`, `block_change`, or `ItemEntity` wool/carpet.
	//    - Stepping / landing on wool or wool carpet.
	if source.BlockOrItemID != "" && IsWoolOrCarpetName(source.BlockOrItemID) {
		return 0
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	if canonicalEv == GameEventBlockPlace && IsWoolOrCarpetBlock(cache.GetBlock(bx, by, bz)) {
		return 0
	}
	if canonicalEv == GameEventStep || canonicalEv == GameEventHitGround {
		feetBelowY := int(math.Floor(y - 0.2))
		if IsWoolOrCarpetBlock(cache.GetBlock(bx, by, bz)) ||
			(feetBelowY != by && IsWoolOrCarpetBlock(cache.GetBlock(bx, feetBelowY, bz))) ||
			(by-1 != feetBelowY && IsWoolOrCarpetBlock(cache.GetBlock(bx, by-1, bz))) {
			return 0
		}
	}

	// 2. Check `#minecraft:ignore_vibrations_sneaking`:
	if source.Sneaking && isSneakIgnoredVibrationEvent(canonicalEv) {
		if freq > 0 && source.Player != nil && s.hasUnoccludedSensorInRange(normDim, cache, x, y, z, freq) {
			s.TriggerAvoidVibration(source.Player)
		}
		return 0
	}

	scheduledCount := 0
	var scratch *sculkEmitScratch

	if isTendrilsClicking {
		// `#minecraft:shrieker_can_listen`: `SculkShriekerBlockEntity` listens within integer
		// `BlockPos.distSqr <= 64` (radius 8) when triggered by a non-spectator player!
		if source.Player != nil && source.Player.Snapshot().GameMode != GameModeSpectator {
			maxR := int(SculkShriekerRelayRadius)
			rSqInt := maxR * maxR
			g := loadSculkSectionGrid(st, normDim, cache, bx, by, bz, maxR)

			for cxIdx := 0; cxIdx <= int(g.maxCX-g.minCX); cxIdx++ {
				for sIdx := 0; sIdx <= g.maxSec-g.minSec; sIdx++ {
					for czIdx := 0; czIdx <= int(g.maxCZ-g.minCZ); czIdx++ {
						snap := g.grid[cxIdx][sIdx][czIdx]
						if snap == nil || len(snap.shriekers) == 0 {
							continue
						}
						for _, sh := range snap.shriekers {
							if sh.shrieking {
								continue
							}
							ibx, iby, ibz := sh.x-bx, sh.y-by, sh.z-bz
							if ibx*ibx+iby*iby+ibz*ibz > rSqInt {
								continue
							}
							woolMode := g.classifyWoolInBox(bx, by, bz, sh.x, sh.y, sh.z)
							if woolMode == woolBoxBitset && g.isOccludedFast(x, y, z, float64(sh.x)+0.5, float64(sh.y)+0.5, float64(sh.z)+0.5) {
								continue
							}
							dx := float64(sh.x) + 0.5 - x
							dy := float64(sh.y) + 0.5 - y
							dz := float64(sh.z) + 0.5 - z
							if scratch == nil {
								scratch = getSculkEmitScratch()
								defer putSculkEmitScratch(scratch)
							}
							scratch.shriekerCands = append(scratch.shriekerCands, sculkShriekerCand{
								x:               sh.x,
								y:               sh.y,
								z:               sh.z,
								canSummon:       sh.canSummon,
								dist32:          float32(math.Sqrt(dx*dx + dy*dy + dz*dz)),
								woolMode:        woolMode,
								needFallbackOcc: woolMode == woolBoxFallback,
							})
						}
					}
				}
			}

			if scratch != nil && len(scratch.shriekerCands) > 0 {
				st.mu.Lock()
				s.ensureSculkLoadedLocked(st)
				currentTick := st.tickCounter
				for _, c := range scratch.shriekerCands {
					key := makeBrewingKey(normDim, c.x, c.y, c.z)
					be := st.shriekers[key]
					if be != nil {
						if be.ShriekingTicks > 0 || be.Listener.Current != nil {
							continue
						}
						if !selectorCanAccept(be.Listener.Selector, c.dist32, 0, currentTick) {
							continue
						}
					}
					if c.needFallbackOcc {
						scratch.shriekerNeedOcc = append(scratch.shriekerNeedOcc, c)
						continue
					}
					info := world.VibrationInfoData{
						GameEvent:      canonicalEv,
						Distance:       c.dist32,
						Pos:            [3]float64{x, y, z},
						HasSourceUUID:  hasSrcUUID,
						SourceUUID:     srcUUID,
						SourceEntityID: srcID,
					}
					if be == nil {
						be = &SculkShriekerBlockEntity{
							Dimension: normDim,
							X:         c.x,
							Y:         c.y,
							Z:         c.z,
							CanSummon: c.canSummon,
							Listener:  world.NewVibrationSystemData(),
						}
						st.shriekers[key] = be
					}
					be.CanSummon = c.canSummon
					if be.Listener.Selector.AddCandidate(info, currentTick) {
						be.TargetPlayer = source.Player
						scratch.updatedShriekers = append(scratch.updatedShriekers, world.WorldSculkShriekerState{
							X:              be.X,
							Y:              be.Y,
							Z:              be.Z,
							WarningLevel:   be.WarningLevel,
							ShriekingTicks: be.ShriekingTicks,
							Listener:       be.Listener.Clone(),
						})
						scheduledCount++
					}
				}
				st.mu.Unlock()

				if len(scratch.shriekerNeedOcc) > 0 {
					passed := scratch.shriekerNeedOcc[:0]
					for _, c := range scratch.shriekerNeedOcc {
						if !cache.IsVibrationOccluded(x, y, z, float64(c.x)+0.5, float64(c.y)+0.5, float64(c.z)+0.5) {
							passed = append(passed, c)
						}
					}
					if len(passed) > 0 {
						st.mu.Lock()
						currentTick := st.tickCounter
						for _, c := range passed {
							key := makeBrewingKey(normDim, c.x, c.y, c.z)
							be := st.shriekers[key]
							if be != nil && (be.ShriekingTicks > 0 || be.Listener.Current != nil) {
								continue
							}
							info := world.VibrationInfoData{
								GameEvent:      canonicalEv,
								Distance:       c.dist32,
								Pos:            [3]float64{x, y, z},
								HasSourceUUID:  hasSrcUUID,
								SourceUUID:     srcUUID,
								SourceEntityID: srcID,
							}
							if be == nil {
								be = &SculkShriekerBlockEntity{
									Dimension: normDim,
									X:         c.x,
									Y:         c.y,
									Z:         c.z,
									CanSummon: c.canSummon,
									Listener:  world.NewVibrationSystemData(),
								}
								st.shriekers[key] = be
							}
							be.CanSummon = c.canSummon
							if be.Listener.Selector.AddCandidate(info, currentTick) {
								be.TargetPlayer = source.Player
								scratch.updatedShriekers = append(scratch.updatedShriekers, world.WorldSculkShriekerState{
									X:              be.X,
									Y:              be.Y,
									Z:              be.Z,
									WarningLevel:   be.WarningLevel,
									ShriekingTicks: be.ShriekingTicks,
									Listener:       be.Listener.Clone(),
								})
								scheduledCount++
							}
						}
						st.mu.Unlock()
					}
				}
			}
		}
	} else {
		// Standard `#minecraft:vibrations` (`freq` in `1..15`): lookup indexed sensors within radius 16.
		maxR := int(CalibratedSculkSensorRadius)
		g := loadSculkSectionGrid(st, normDim, cache, bx, by, bz, maxR)
		isSelfBlockEv := canonicalEv == GameEventBlockPlace || canonicalEv == GameEventBlockDestroy

		for cxIdx := 0; cxIdx <= int(g.maxCX-g.minCX); cxIdx++ {
			for sIdx := 0; sIdx <= g.maxSec-g.minSec; sIdx++ {
				for czIdx := 0; czIdx <= int(g.maxCZ-g.minCZ); czIdx++ {
					snap := g.grid[cxIdx][sIdx][czIdx]
					if snap == nil || len(snap.sensors) == 0 {
						continue
					}
					for _, sn := range snap.sensors {
						if sn.phase != SculkSensorPhaseInactive {
							continue
						}
						if excludeSensor != nil && excludeSensor.x == sn.x && excludeSensor.y == sn.y && excludeSensor.z == sn.z {
							continue
						}
						// `SculkSensorBlockEntity$VibrationUser.canReceiveVibration`: ignore self place/destroy!
						if isSelfBlockEv && bx == sn.x && by == sn.y && bz == sn.z {
							continue
						}
						rInt := int(SculkSensorRadius)
						if sn.calibrated {
							rInt = int(CalibratedSculkSensorRadius)
						}
						// `EuclideanGameEventListenerRegistry`: integer `BlockPos.distSqr <= radius * radius`!
						ibx, iby, ibz := sn.x-bx, sn.y-by, sn.z-bz
						if ibx*ibx+iby*iby+ibz*ibz > rInt*rInt {
							continue
						}
						woolMode := g.classifyWoolInBox(bx, by, bz, sn.x, sn.y, sn.z)
						if woolMode == woolBoxBitset && g.isOccludedFast(x, y, z, float64(sn.x)+0.5, float64(sn.y)+0.5, float64(sn.z)+0.5) {
							continue
						}
						dx := float64(sn.x) + 0.5 - x
						dy := float64(sn.y) + 0.5 - y
						dz := float64(sn.z) + 0.5 - z
						if scratch == nil {
							scratch = getSculkEmitScratch()
							defer putSculkEmitScratch(scratch)
						}
						scratch.sensorCands = append(scratch.sensorCands, sculkSensorCand{
							x:               sn.x,
							y:               sn.y,
							z:               sn.z,
							calibrated:      sn.calibrated,
							phase:           sn.phase,
							power:           sn.power,
							dist32:          float32(math.Sqrt(dx*dx + dy*dy + dz*dz)),
							woolMode:        woolMode,
							needFallbackOcc: woolMode == woolBoxFallback,
						})
					}
				}
			}
		}

		if scratch != nil && len(scratch.sensorCands) > 0 {
			st.mu.Lock()
			s.ensureSculkLoadedLocked(st)
			currentTick := st.tickCounter
			for _, c := range scratch.sensorCands {
				key := makeBrewingKey(normDim, c.x, c.y, c.z)
				be := st.sensors[key]
				if be != nil {
					ensureSensorListenerSynced(be)
					if be.Phase != SculkSensorPhaseInactive || be.Listener.Current != nil {
						continue
					}
					if !selectorCanAccept(be.Listener.Selector, c.dist32, freq, currentTick) {
						continue
					}
				}
				if c.calibrated || c.needFallbackOcc {
					scratch.sensorNeedCheck = append(scratch.sensorNeedCheck, c)
					continue
				}
				info := world.VibrationInfoData{
					GameEvent:      canonicalEv,
					Distance:       c.dist32,
					Pos:            [3]float64{x, y, z},
					HasSourceUUID:  hasSrcUUID,
					SourceUUID:     srcUUID,
					SourceEntityID: srcID,
				}
				if be == nil {
					be = &SculkSensorBlockEntity{
						Dimension:  normDim,
						X:          c.x,
						Y:          c.y,
						Z:          c.z,
						Calibrated: c.calibrated,
						Phase:      c.phase,
						Power:      c.power,
						Listener:   world.NewVibrationSystemData(),
					}
					st.sensors[key] = be
				}
				be.Calibrated = c.calibrated
				if be.Listener.Selector.AddCandidate(info, currentTick) {
					s.syncSensorPendingFromListener(be, source.Player)
					scratch.updatedSensors = append(scratch.updatedSensors, world.WorldSculkSensorState{
						X:                      be.X,
						Y:                      be.Y,
						Z:                      be.Z,
						Calibrated:             be.Calibrated,
						LastVibrationFrequency: be.LastVibrationFrequency,
						PhaseTicks:             be.PhaseTicks,
						Listener:               be.Listener.Clone(),
					})
					scheduledCount++
				}
			}
			st.mu.Unlock()

			if len(scratch.sensorNeedCheck) > 0 {
				passed := scratch.sensorNeedCheck[:0]
				for _, c := range scratch.sensorNeedCheck {
					if c.calibrated {
						if calFilter := cache.CalibratedSculkSensorInputPower(c.x, c.y, c.z); calFilter > 0 && calFilter != freq {
							continue
						}
					}
					if c.needFallbackOcc {
						if cache.IsVibrationOccluded(x, y, z, float64(c.x)+0.5, float64(c.y)+0.5, float64(c.z)+0.5) {
							continue
						}
					}
					passed = append(passed, c)
				}
				if len(passed) > 0 {
					st.mu.Lock()
					currentTick := st.tickCounter
					for _, c := range passed {
						key := makeBrewingKey(normDim, c.x, c.y, c.z)
						be := st.sensors[key]
						if be != nil {
							ensureSensorListenerSynced(be)
							if be.Phase != SculkSensorPhaseInactive || be.Listener.Current != nil {
								continue
							}
						}
						info := world.VibrationInfoData{
							GameEvent:      canonicalEv,
							Distance:       c.dist32,
							Pos:            [3]float64{x, y, z},
							HasSourceUUID:  hasSrcUUID,
							SourceUUID:     srcUUID,
							SourceEntityID: srcID,
						}
						if be == nil {
							be = &SculkSensorBlockEntity{
								Dimension:  normDim,
								X:          c.x,
								Y:          c.y,
								Z:          c.z,
								Calibrated: c.calibrated,
								Phase:      c.phase,
								Power:      c.power,
								Listener:   world.NewVibrationSystemData(),
							}
							st.sensors[key] = be
						}
						be.Calibrated = c.calibrated
						if be.Listener.Selector.AddCandidate(info, currentTick) {
							s.syncSensorPendingFromListener(be, source.Player)
							scratch.updatedSensors = append(scratch.updatedSensors, world.WorldSculkSensorState{
								X:                      be.X,
								Y:                      be.Y,
								Z:                      be.Z,
								Calibrated:             be.Calibrated,
								LastVibrationFrequency: be.LastVibrationFrequency,
								PhaseTicks:             be.PhaseTicks,
								Listener:               be.Listener.Clone(),
							})
							scheduledCount++
						}
					}
					st.mu.Unlock()
				}
			}
		}
	}

	if scratch != nil {
		for i := range scratch.updatedSensors {
			cache.SetWorldSculkSensorState(scratch.updatedSensors[i])
		}
		for i := range scratch.updatedShriekers {
			cache.SetWorldSculkShriekerState(scratch.updatedShriekers[i])
		}
	}

	if scheduledCount > 0 {
		_ = s.SaveSculk()
	}
	if excludeSensor == nil && hasWardens {
		s.NotifyWardensOfVibration(VibrationEvent{
			Dimension:      normDim,
			Type:           canonicalEv,
			X:              x,
			Y:              y,
			Z:              z,
			SourceEntityID: srcID,
			Player:         source.Player,
			Sneaking:       source.Sneaking,
			BlockOrItemID:  source.BlockOrItemID,
		})
	}
	return scheduledCount
}

func (s *Server) hasUnoccludedSensorInRange(dim string, cache *world.Cache, x, y, z float64, freq int) bool {
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	maxR := int(CalibratedSculkSensorRadius)
	g := loadSculkSectionGrid(s.sculkState(), dim, cache, bx, by, bz, maxR)

	for cxIdx := 0; cxIdx <= int(g.maxCX-g.minCX); cxIdx++ {
		for sIdx := 0; sIdx <= g.maxSec-g.minSec; sIdx++ {
			for czIdx := 0; czIdx <= int(g.maxCZ-g.minCZ); czIdx++ {
				snap := g.grid[cxIdx][sIdx][czIdx]
				if snap == nil || len(snap.sensors) == 0 {
					continue
				}
				for _, sn := range snap.sensors {
					if sn.phase != SculkSensorPhaseInactive {
						continue
					}
					rInt := int(SculkSensorRadius)
					if sn.calibrated {
						rInt = int(CalibratedSculkSensorRadius)
					}
					ibx, iby, ibz := sn.x-bx, sn.y-by, sn.z-bz
					if ibx*ibx+iby*iby+ibz*ibz > rInt*rInt {
						continue
					}
					if sn.calibrated {
						if calFilter := cache.CalibratedSculkSensorInputPower(sn.x, sn.y, sn.z); calFilter > 0 && calFilter != freq {
							continue
						}
					}
					woolMode := g.classifyWoolInBox(bx, by, bz, sn.x, sn.y, sn.z)
					if woolMode == woolBoxNone {
						return true
					}
					cx, cy, cz := float64(sn.x)+0.5, float64(sn.y)+0.5, float64(sn.z)+0.5
					if woolMode == woolBoxBitset {
						if !g.isOccludedFast(x, y, z, cx, cy, cz) {
							return true
						}
						continue
					}
					if !cache.IsVibrationOccluded(x, y, z, cx, cy, cz) {
						return true
					}
				}
			}
		}
	}
	return false
}

type resonanceEmission struct {
	dim        string
	x, y, z    float64
	freq       int
	player     *PlayerSession
	entityID   int32
	fromSensor brewingKey
}

type tendrilsClickEmission struct {
	dim        string
	sx, sy, sz int
	player     *PlayerSession
	entityID   int32
}

func (s *Server) tickSingleSculkSensor(k brewingKey, currentTick int64) (changed bool, resonances []resonanceEmission, click *tendrilsClickEmission) {
	ch, res, cl, hasClick := s.tickSingleSculkSensorWithCache(s.sculkState(), k, s.sculkDimensionCache(k.dim), currentTick, s.hasConnectedPlayers(), nil)
	if hasClick {
		click = &cl
	}
	return ch, res, click
}

func (s *Server) tickSingleSculkSensorWithCache(
	st *serverSculkState,
	k brewingKey,
	cache *world.Cache,
	currentTick int64,
	hasPlayers bool,
	resonances []resonanceEmission,
) (changed bool, outResonances []resonanceEmission, click tendrilsClickEmission, hasClick bool) {
	outResonances = resonances
	if cache == nil {
		return false, outResonances, click, false
	}
	bState := cache.GetBlock(k.x, k.y, k.z)
	curPhase, _, waterlogged, calibrated, facing, ok := ParseSculkSensorState(bState)
	if !ok {
		st.mu.Lock()
		delete(st.sensors, k)
		st.mu.Unlock()
		cache.DeleteWorldSculkSensorState(k.x, k.y, k.z)
		res := cache.UpdateComparatorsAround(k.x, k.y, k.z)
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(k.dim, cache, res.Changes, res.LightChanged)
		}
		return true, outResonances, click, false
	}

	st.mu.Lock()
	be := st.sensors[k]
	if be == nil {
		st.mu.Unlock()
		return false, outResonances, click, false
	}
	be.Calibrated = calibrated
	if be.Phase == "" || be.Phase != curPhase {
		be.Phase = curPhase
	}
	ensureSensorListenerSynced(be)

	var (
		nextPhase      = be.Phase
		nextPower      = be.Power
		updateBlock    bool
		updateComp     bool
		playClickStart bool
		playClickStop  bool
		activatedFreq  int
		activatedBy    *PlayerSession
		activatedEntID int32
		ws             world.WorldSculkSensorState
	)

	// 1. `VibrationSystem$Ticker.tick`: promote `VibrationSelector` candidate when `Current == nil`,
	//    and advance in-flight `TravelTimeInTicks`!
	if be.Listener.Current == nil {
		if cand, ok := be.Listener.Selector.ChosenCandidate(currentTick); ok {
			be.Listener.Current = cand
			be.Listener.TravelTimeInTicks = int(math.Floor(float64(cand.Distance)))
			be.Listener.Selector.StartOver()
			changed = true
		}
	}
	if be.Listener.Current != nil {
		if be.Listener.TravelTimeInTicks > 0 {
			be.Listener.TravelTimeInTicks--
			changed = true
		}
		if be.Listener.TravelTimeInTicks <= 0 {
			vib := be.Listener.Current
			var prevPlayer *PlayerSession
			var prevEntID int32
			if be.Pending != nil {
				prevPlayer = be.Pending.Player
				prevEntID = be.Pending.EntityID
			}
			be.Listener.Current = nil
			be.Listener.TravelTimeInTicks = 0
			be.Pending = nil
			changed = true

			// Re-validate `canReceiveVibration` on arrival (`phase == inactive` & calibrated filter):
			canActivate := curPhase == SculkSensorPhaseInactive
			freq := VibrationFrequency(vib.GameEvent)
			if canActivate && calibrated {
				if calFilter := cache.CalibratedSculkSensorInputPower(k.x, k.y, k.z); calFilter > 0 && calFilter != freq {
					canActivate = false
				}
			}
			if canActivate && freq > 0 {
				// `VibrationSystem$User.receiveVibration`: power uses integer BlockPos distance!
				vbx := int(math.Floor(vib.Pos[0]))
				vby := int(math.Floor(vib.Pos[1]))
				vbz := int(math.Floor(vib.Pos[2]))
				dbx, dby, dbz := vbx-k.x, vby-k.y, vbz-k.z
				blockDist := float64(float32(math.Sqrt(float64(dbx*dbx + dby*dby + dbz*dbz))))
				maxR := SculkSensorRadius
				if calibrated {
					maxR = CalibratedSculkSensorRadius
				}
				nextPower = SculkSensorSignalForDistance(blockDist, maxR)
				nextPhase = SculkSensorPhaseActive
				if calibrated {
					be.PhaseTicks = CalibratedSculkSensorActiveTicks
				} else {
					be.PhaseTicks = SculkSensorActiveTicks
				}
				be.Phase = nextPhase
				be.Power = nextPower
				be.LastVibrationFrequency = freq
				updateBlock = true
				updateComp = true
				playClickStart = !waterlogged
				activatedFreq = freq
				activatedBy = s.resolveVibrationPlayer(vib, prevPlayer)
				activatedEntID = vib.SourceEntityID
				if activatedEntID == 0 {
					activatedEntID = prevEntID
				}
				if activatedEntID == 0 && activatedBy != nil {
					activatedEntID = activatedBy.EntityID
				}
			}
		} else if be.Pending != nil && be.Pending.Event == be.Listener.Current.GameEvent {
			be.Pending.TicksRemaining = be.Listener.TravelTimeInTicks
		} else {
			s.syncSensorPendingFromListener(be, nil)
		}
	} else {
		// 2. Scheduled block tick for `ACTIVE -> COOLDOWN` (`30` / `10` ticks) and `COOLDOWN -> INACTIVE` (`10` ticks):
		switch curPhase {
		case SculkSensorPhaseActive:
			be.PhaseTicks--
			changed = true
			if be.PhaseTicks <= 0 {
				nextPhase = SculkSensorPhaseCooldown
				nextPower = 0
				be.Phase = nextPhase
				be.PhaseTicks = SculkSensorCooldownTicks
				be.Power = 0
				updateBlock = true
				updateComp = true
			}
		case SculkSensorPhaseCooldown:
			be.PhaseTicks--
			changed = true
			if be.PhaseTicks <= 0 {
				nextPhase = SculkSensorPhaseInactive
				nextPower = 0
				be.Phase = nextPhase
				be.PhaseTicks = 0
				be.Power = 0
				updateBlock = true
				// Vanilla `SculkSensorBlock.tick` (`sculk_javap.txt:2461-2481`):
				// `SCULK_CLICKING_STOP` plays on `COOLDOWN -> INACTIVE` when `!waterlogged`!
				playClickStop = !waterlogged
			}
		}
	}

	if changed {
		ws = world.WorldSculkSensorState{
			X:                      be.X,
			Y:                      be.Y,
			Z:                      be.Z,
			Calibrated:             be.Calibrated,
			LastVibrationFrequency: be.LastVibrationFrequency,
			PhaseTicks:             be.PhaseTicks,
			Listener:               be.Listener.Clone(),
		}
	}
	st.mu.Unlock()

	if changed {
		cache.SetWorldSculkSensorState(ws)
	}

	if updateBlock {
		s.ensureSculkRedstoneBoundWithState(st, k.dim)
		var targetState uint16
		if calibrated {
			targetState = CalibratedSculkSensorBlockState(facing, nextPhase, nextPower, waterlogged)
		} else {
			targetState = SculkSensorBlockState(nextPhase, nextPower, waterlogged)
		}
		_, res := cache.ApplySculkSensorRedstoneState(k.x, k.y, k.z, targetState)
		if updateComp {
			compRes := cache.UpdateComparatorsAround(k.x, k.y, k.z)
			if len(compRes.Changes) > 0 {
				res.Changes = append(res.Changes, compRes.Changes...)
			}
		}
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(k.dim, cache, res.Changes, res.LightChanged)
		}
	}

	if hasPlayers {
		cx := int32(k.x >> 4)
		cz := int32(k.z >> 4)
		if playClickStart {
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundSculkSensorClicking, SoundSourceBlocks, float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5, 1.0, 1.0, 0))
		} else if playClickStop {
			s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundSculkSensorClickingStop, SoundSourceBlocks, float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5, 1.0, 1.0, 0))
		}
	}

	if activatedFreq > 0 {
		for _, am := range cache.FindAdjacentAmethystBlocks(k.x, k.y, k.z) {
			ax, ay, az := am[0], am[1], am[2]
			if hasPlayers {
				s.BroadcastDimensionChunk(k.dim, int32(ax>>4), int32(az>>4), PlaySoundPacketID,
					EncodeSoundPacket(SoundAmethystBlockResonate, SoundSourceBlocks, float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, 1.0, 1.0, 0))
			}
			outResonances = append(outResonances, resonanceEmission{
				dim:        k.dim,
				x:          float64(ax) + 0.5,
				y:          float64(ay) + 0.5,
				z:          float64(az) + 0.5,
				freq:       activatedFreq,
				player:     activatedBy,
				entityID:   activatedEntID,
				fromSensor: k,
			})
		}
		click = tendrilsClickEmission{
			dim:      k.dim,
			sx:       k.x,
			sy:       k.y,
			sz:       k.z,
			player:   activatedBy,
			entityID: activatedEntID,
		}
		hasClick = true
	}

	return changed, outResonances, click, hasClick
}

// StepOnSculkSensor handles an entity or player stepping directly on top of a
// `minecraft:sculk_sensor` or `minecraft:calibrated_sculk_sensor` at (x, y, z)
// (`SculkSensorBlock.stepOn` in vanilla 26.1.2):
//   - If `sneaking` (or `session.IsSneaking()`) is true, suppresses activation
//     and grants `minecraft:adventure/avoid_vibration` ("Sneak 100") to `session`.
//   - Otherwise immediately activates an `inactive` sensor with `power=15` and
//     `last_vibration_frequency=1` (`minecraft:step`), emitting amethyst resonance
//     and `minecraft:sculk_sensor_tendrils_clicking`.
func (s *Server) StepOnSculkSensor(session *PlayerSession, entityID int32, x, y, z int, sneaking bool) bool {
	if s == nil {
		return false
	}
	s.syncSculkFromWorldCaches()
	if session != nil && session.IsSneaking() {
		sneaking = true
	}
	if entityID == 0 && session != nil {
		entityID = session.EntityID
	}
	if entityID != 0 && s.hasAnyActiveWardens() && s.IsWardenEntity(entityID) {
		return false
	}
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	normDim := normalizeSculkDim(dim)
	cache := s.sculkDimensionCache(normDim)
	if cache == nil {
		return false
	}
	bState := cache.GetBlock(x, y, z)
	phase, _, waterlogged, calibrated, facing, ok := ParseSculkSensorState(bState)
	if !ok || phase != SculkSensorPhaseInactive {
		return false
	}
	if calibrated {
		if calFilter := cache.CalibratedSculkSensorInputPower(x, y, z); calFilter > 0 && calFilter != 1 {
			return false
		}
	}
	if sneaking {
		if session != nil {
			s.TriggerAvoidVibration(session)
		}
		return false
	}

	st := s.sculkState()
	if !st.wardenHooksReady.Load() {
		s.EnsureWardenSummonHook()
	}
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, x, y, z)
	be := st.sensors[key]
	if be != nil && be.Phase != SculkSensorPhaseInactive {
		st.mu.Unlock()
		return false
	}
	if be == nil {
		be = &SculkSensorBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Listener:  world.NewVibrationSystemData(),
		}
		st.sensors[key] = be
	}
	be.Calibrated = calibrated
	be.Phase = SculkSensorPhaseActive
	if calibrated {
		be.PhaseTicks = CalibratedSculkSensorActiveTicks
	} else {
		be.PhaseTicks = SculkSensorActiveTicks
	}
	be.Power = world.MaxRedstonePower
	be.LastVibrationFrequency = 1
	be.Pending = nil
	ws := world.WorldSculkSensorState{
		X:                      be.X,
		Y:                      be.Y,
		Z:                      be.Z,
		Calibrated:             be.Calibrated,
		LastVibrationFrequency: be.LastVibrationFrequency,
		PhaseTicks:             be.PhaseTicks,
		Listener:               be.Listener.Clone(),
	}
	st.mu.Unlock()

	cache.SetWorldSculkSensorState(ws)

	s.ensureSculkRedstoneBound(normDim)
	var targetState uint16
	if calibrated {
		targetState = CalibratedSculkSensorBlockState(facing, SculkSensorPhaseActive, world.MaxRedstonePower, waterlogged)
	} else {
		targetState = SculkSensorBlockState(SculkSensorPhaseActive, world.MaxRedstonePower, waterlogged)
	}
	_, res := cache.ApplySculkSensorRedstoneState(x, y, z, targetState)
	compRes := cache.UpdateComparatorsAround(x, y, z)
	res.Changes = append(res.Changes, compRes.Changes...)
	if len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
	}
	hasPlayers := s.hasConnectedPlayers()
	if !waterlogged && hasPlayers {
		s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlaySoundPacketID,
			EncodeSoundPacket(SoundSculkSensorClicking, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	}
	for _, am := range cache.FindAdjacentAmethystBlocks(x, y, z) {
		ax, ay, az := am[0], am[1], am[2]
		if hasPlayers {
			s.BroadcastDimensionChunk(normDim, int32(ax>>4), int32(az>>4), PlaySoundPacketID,
				EncodeSoundPacket(SoundAmethystBlockResonate, SoundSourceBlocks, float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, 1.0, 1.0, 0))
		}
		from := key
		s.emitGameEventInternal(normDim, ResonateGameEvent(1), float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, VibrationSource{
			Player:   session,
			EntityID: entityID,
		}, &from)
	}
	s.emitGameEventInternal(normDim, GameEventSculkSensorTendrilsClicking,
		float64(x)+0.5, float64(y)+0.5, float64(z)+0.5,
		VibrationSource{
			Player:   session,
			EntityID: entityID,
		}, nil)
	_ = s.SaveSculk()
	return true
}
