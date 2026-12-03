package world

import (
	"errors"
	"fmt"
	"sort"
)

// ensureLight calculates an exact center-chunk solution from a 3x3 block
// neighborhood. Light attenuates to zero within 15 blocks, so chunks outside
// that neighborhood cannot affect the center chunk.
func (c *Cache) ensureLight(chunk *Chunk) error {
	c.lightMu.RLock()
	defer c.lightMu.RUnlock()
	return c.ensureLightLocked(chunk)
}

func (c *Cache) ensureLightLocked(chunk *Chunk) error {
	for {
		chunk.mu.RLock()
		wasLightReady := chunk.lightReady
		validated := chunk.lightValidated
		revision := chunk.revision.Load()
		chunk.mu.RUnlock()
		if wasLightReady && validated {
			return nil
		}

		volume := acquireLightVolume3x3(int(chunk.X-1), int(chunk.Z-1))
		chunk.mu.RLock()
		if chunk.revision.Load() != revision {
			chunk.mu.RUnlock()
			releaseLightVolume3x3(volume)
			continue
		}
		volume.loadChunkBlocks(chunk)
		chunk.mu.RUnlock()

		var loadErr error
		for dz := int32(-1); dz <= 1 && loadErr == nil; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				if dx == 0 && dz == 0 {
					continue
				}
				if err := c.copyLightInput(chunk.X+dx, chunk.Z+dz, volume, false, false); err != nil {
					loadErr = err
					break
				}
			}
		}
		if loadErr != nil {
			releaseLightVolume3x3(volume)
			return loadErr
		}

		volume.calculate()

		chunk.mu.Lock()
		if chunk.revision.Load() != revision {
			chunk.mu.Unlock()
			releaseLightVolume3x3(volume)
			continue
		}
		changed := chunk.installLight(volume)
		if wasLightReady && changed {
			revision = chunk.revision.Add(1)
		}
		chunk.mu.Unlock()
		releaseLightVolume3x3(volume)

		c.mu.Lock()
		key := [2]int32{chunk.X, chunk.Z}
		delete(c.frames, key)
		if c.store != nil && wasLightReady && changed {
			c.dirty[key] = revision
		}
		c.mu.Unlock()
		return nil
	}
}

func (c *Cache) copyLightInputBlocks(cx, cz int32, volume *lightVolume) error {
	return c.copyLightInput(cx, cz, volume, false, false)
}

func (c *Cache) copyLightInput(cx, cz int32, volume *lightVolume, loadSky, loadBlock bool) error {
	loadChunk := func(ch *Chunk) {
		ch.mu.RLock()
		if loadSky || loadBlock {
			volume.loadChunkData(ch, loadSky, loadBlock)
		} else {
			volume.loadChunkBlocks(ch)
		}
		ch.mu.RUnlock()
	}

	key := [2]int32{cx, cz}
	// A cache smaller than the required 3x3 neighborhood cannot retain these
	// inputs usefully. Keep misses detached to avoid evicting the requested
	// center chunk and churning the LRU on every frame.
	if c.maxChunks > 0 && c.maxChunks < 9 {
		c.mu.Lock()
		if chunk := c.chunks[key]; chunk != nil {
			c.touch(key)
			c.mu.Unlock()
			loadChunk(chunk)
			return nil
		}
		if pending := c.loads[key]; pending != nil {
			c.mu.Unlock()
			<-pending.done
			if pending.err != nil {
				return pending.err
			}
			loadChunk(pending.ch)
			return nil
		}
		c.mu.Unlock()
		if c.store != nil {
			loaded, err := c.store.LoadChunk(cx, cz)
			if err == nil {
				loadChunk(loaded)
				return nil
			}
			if !errors.Is(err, ErrChunkNotFound) {
				return fmt.Errorf("world: load light neighbor (%d,%d): %w", cx, cz, err)
			}
		}
		generated := c.gen(cx, cz)
		if generated == nil {
			return fmt.Errorf("world: generator returned nil light neighbor (%d,%d)", cx, cz)
		}
		c.mu.Lock()
		dt := c.dimType
		c.mu.Unlock()
		applyDimensionTypeToChunk(generated, dt)
		loadChunk(generated)
		return nil
	}

	release := c.beginUse(key)
	defer release()
	chunk, err := c.chunkAtErr(cx, cz)
	if err != nil {
		return fmt.Errorf("world: load light neighbor (%d,%d): %w", cx, cz, err)
	}
	loadChunk(chunk)
	return nil
}

func (c *Cache) cachedLightNeighborhood(cx, cz int32) map[[2]int32]*Chunk {
	c.mu.Lock()
	defer c.mu.Unlock()
	chunks := make(map[[2]int32]*Chunk, 9)
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			key := [2]int32{cx + dx, cz + dz}
			if chunk := c.chunks[key]; chunk != nil {
				chunks[key] = chunk
				c.touch(key)
			}
		}
	}
	return chunks
}

// chunkSkySourceStopY returns the lowest Y in column (lx, lz) of ch that
// receives unobstructed direct sky light (matching lightVolume.colSkyStopY).
// Caller must hold at least ch.mu.RLock().
func chunkSkySourceStopY(ch *Chunk, lx, lz int) int {
	startSec, endSec := ch.sectionBounds()
	minY := ch.minY()
	from := StateAir
	colBase := (lz << 4) | lx
	for si := endSec - 1; si >= startSec; si-- {
		sec := ch.sections[si]
		if sec == nil {
			if from != StateAir && fastLightShapeOccludes(from, StateAir, 0) {
				return MinY + (si << 4) + 16
			}
			from = StateAir
			continue
		}
		for ly := 15; ly >= 0; ly-- {
			state := sec[(ly<<8)|colBase]
			if state == StateAir && from == StateAir {
				continue
			}
			if lightOpacity(state) != 0 || fastLightShapeOccludes(from, state, 0) {
				return MinY + (si << 4) + ly + 1
			}
			from = state
		}
	}
	return minY
}

// checkLightInvarianceLocked checks in O(1) directly against live chunks
// whether the single block change at (x, y, z) leaves block light and/or sky
// light at an exact fixed point, allowing updateLightAfterBlockLocked to skip
// loading or relaxing any unchanged channel (and skip the entire 3x3 volume
// when both channels are invariant).
func (c *Cache) checkLightInvarianceLocked(x, y, z int, live map[[2]int32]*Chunk) (blockInvariant, skyInvariant bool) {
	cxMin, cxMax := int32((x-2)>>4), int32((x+2)>>4)
	czMin, czMax := int32((z-2)>>4), int32((z+2)>>4)

	var grid [2][2]*Chunk
	var locked [4]*Chunk
	nLocked := 0
	for cz := czMin; cz <= czMax; cz++ {
		for cx := cxMin; cx <= cxMax; cx++ {
			ch := live[[2]int32{cx, cz}]
			if ch == nil {
				return false, false
			}
			grid[cz-czMin][cx-cxMin] = ch
			locked[nLocked] = ch
			nLocked++
		}
	}

	for i := 0; i < nLocked; i++ {
		locked[i].mu.RLock()
	}
	defer func() {
		for i := nLocked - 1; i >= 0; i-- {
			locked[i].mu.RUnlock()
		}
	}()

	center := grid[int32(z>>4)-czMin][int32(x>>4)-cxMin]
	minY := center.minY()
	maxY := center.maxY()
	noSky := center.noSkylight
	if y < minY || y >= maxY {
		return false, false
	}
	for i := 0; i < nLocked; i++ {
		ch := locked[i]
		if !ch.lightReady || ch.minY() != minY || ch.maxY() != maxY || ch.noSkylight != noSky {
			return false, false
		}
	}

	chunkAt := func(wx, wz int) *Chunk {
		return grid[int32(wz>>4)-czMin][int32(wx>>4)-cxMin]
	}
	blockAt := func(wx, wy, wz int) uint16 {
		return chunkAt(wx, wz).getBlock(wx&15, wy, wz&15)
	}
	blockLightAt := func(wx, wy, wz int) byte {
		return chunkAt(wx, wz).getLight(true, wx&15, wy, wz&15)
	}
	skyLightAt := func(wx, wy, wz int) byte {
		return chunkAt(wx, wz).getLight(false, wx&15, wy, wz&15)
	}

	// Build the 7 block-change seeds: (x, y, z) and its 6 face neighbors.
	var seeds [7]lightNode
	nSeeds := 1
	seeds[0] = lightNode{x, y, z}
	for _, d := range lightDirections {
		sy := y + d.y
		if sy >= minY && sy < maxY {
			seeds[nSeeds] = lightNode{x + d.x, sy, z + d.z}
			nSeeds++
		}
	}

	// 1. Block light fixed-point check on all 7 seeds.
	blockInvariant = true
	for i := 0; i < nSeeds; i++ {
		s := seeds[i]
		state := blockAt(s.x, s.y, s.z)
		desired := lightEmission(state)
		attenuation := lightOpacity(state)
		if attenuation < 1 {
			attenuation = 1
		}
		if desired < 14 && attenuation < 15 {
			stateShapeAware := isLightShapeAware(state)
			for dir, d := range lightDirections {
				ny := s.y + d.y
				if ny < minY || ny >= maxY {
					continue
				}
				nx, nz := s.x+d.x, s.z+d.z
				neighbor := blockLightAt(nx, ny, nz)
				if neighbor <= attenuation {
					continue
				}
				cand := neighbor - attenuation
				if cand <= desired {
					continue
				}
				nstate := blockAt(nx, ny, nz)
				if (stateShapeAware || isLightShapeAware(nstate)) && lightShapeOccludes(nstate, state, oppositeLightDir[dir]) {
					continue
				}
				desired = cand
			}
		}
		if desired != blockLightAt(s.x, s.y, s.z) {
			blockInvariant = false
			break
		}
	}

	if noSky {
		return blockInvariant, true
	}

	// 2. Sky light fixed-point check.
	// First verify direct sky-source status in column (x, z) did not change at y
	// or y-1 (which by induction guarantees skySources is unchanged everywhere).
	centerStopY := chunkSkySourceStopY(center, x&15, z&15)
	if (y >= centerStopY) != (skyLightAt(x, y, z) == 15) {
		return blockInvariant, false
	}
	if y > minY && ((y-1 >= centerStopY) != (skyLightAt(x, y-1, z) == 15)) {
		return blockInvariant, false
	}

	skyInvariant = true
	for i := 0; i < nSeeds; i++ {
		s := seeds[i]
		var stopY int
		if s.x == x && s.z == z {
			stopY = centerStopY
		} else {
			stopY = chunkSkySourceStopY(chunkAt(s.x, s.z), s.x&15, s.z&15)
		}
		var desired byte
		if s.y >= stopY {
			desired = 15
		} else {
			state := blockAt(s.x, s.y, s.z)
			attenuation := lightOpacity(state)
			if attenuation < 1 {
				attenuation = 1
			}
			if attenuation < 15 {
				stateShapeAware := isLightShapeAware(state)
				for dir, d := range lightDirections {
					ny := s.y + d.y
					if ny < minY || ny >= maxY {
						continue
					}
					nx, nz := s.x+d.x, s.z+d.z
					neighbor := skyLightAt(nx, ny, nz)
					if neighbor <= attenuation {
						continue
					}
					cand := neighbor - attenuation
					if cand <= desired {
						continue
					}
					nstate := blockAt(nx, ny, nz)
					if (stateShapeAware || isLightShapeAware(nstate)) && lightShapeOccludes(nstate, state, oppositeLightDir[dir]) {
						continue
					}
					desired = cand
				}
			}
		}
		if desired != skyLightAt(s.x, s.y, s.z) {
			skyInvariant = false
			break
		}
	}

	return blockInvariant, skyInvariant
}

func (c *Cache) updateLightAfterBlockLocked(x, y, z int, live map[[2]int32]*Chunk) ([]ChunkPos, error) {
	blockInvariant, skyInvariant := c.checkLightInvarianceLocked(x, y, z, live)
	if blockInvariant && skyInvariant {
		return nil, nil
	}
	needBlock := !blockInvariant
	needSky := !skyInvariant

	cx, cz := int32(x>>4), int32(z>>4)
	volume := acquireLightVolume3x3(int(cx-1), int(cz-1))
	defer releaseLightVolume3x3(volume)

	var wasReady [9]bool
	var wasNoSky [9]bool
	loadAll := func(loadSky, loadBlock bool) error {
		for dz := int32(-1); dz <= 1; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				key := [2]int32{cx + dx, cz + dz}
				slot := int(dz+1)*3 + int(dx+1)
				if chunk := live[key]; chunk != nil {
					chunk.mu.RLock()
					wasReady[slot] = chunk.lightReady
					wasNoSky[slot] = chunk.noSkylight
					volume.loadChunkData(chunk, loadSky, loadBlock)
					chunk.mu.RUnlock()
					continue
				}
				if err := c.copyLightInput(key[0], key[1], volume, loadSky, loadBlock); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := loadAll(needSky, needBlock); err != nil {
		return nil, err
	}
	if !needSky || !needBlock {
		allReady := true
		for dz := int32(-1); dz <= 1 && allReady; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				key := [2]int32{cx + dx, cz + dz}
				if live[key] != nil && !wasReady[int(dz+1)*3+int(dx+1)] {
					allReady = false
					break
				}
			}
		}
		if !allReady {
			needSky = true
			needBlock = true
			if err := loadAll(true, true); err != nil {
				return nil, err
			}
		}
	}

	volume.relaxBlockChangeChannels(x-volume.minX, y, z-volume.minZ, needBlock, needSky)

	var keysBuf [9][2]int32
	keys := keysBuf[:0]
	for key := range live {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})

	var changed []ChunkPos
	for _, key := range keys {
		chunk := live[key]
		dx := int(key[0] - (cx - 1))
		dz := int(key[1] - (cz - 1))
		slot := dz*3 + dx
		useMasked := dx >= 0 && dx < 3 && dz >= 0 && dz < 3 && wasReady[slot] && wasNoSky[slot] == volume.noSky
		var skyMask, blkMask uint32
		if useMasked {
			skyMask = volume.skyChangedSecs[slot]
			blkMask = volume.blockChangedSecs[slot]
			if skyMask == 0 && blkMask == 0 {
				continue
			}
		}

		chunk.mu.Lock()
		var didChange bool
		if useMasked {
			didChange = chunk.installLightMasked(volume, skyMask, blkMask, false)
		} else {
			didChange = chunk.installLight(volume)
		}
		if didChange {
			chunk.revision.Add(1)
			changed = append(changed, ChunkPos{X: key[0], Z: key[1]})
		}
		revision := chunk.revision.Load()
		chunk.mu.Unlock()

		if didChange {
			c.mu.Lock()
			delete(c.frames, key)
			if c.store != nil {
				c.dirty[key] = revision
			}
			c.touch(key)
			c.mu.Unlock()
		}
	}
	return changed, nil
}
