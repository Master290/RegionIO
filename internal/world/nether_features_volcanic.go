package world

import (
	"fmt"

	"regionio/internal/worldgen"
)

func (r *decorationRegion) forEachVeryBiasedNetherSpring(
	set *worldgen.FeatureSet,
	cf *netherCompiledFeature,
	mask [4]uint64,
	hasMask bool,
	stage int,
	random *worldgen.WorldgenRandom,
	origin worldgen.FeaturePosition,
) error {
	const (
		count = 20
		inner = 8
	)
	lo := r.genMinY()
	hi := lo + r.genHeight() - 1 - inner
	for i := 0; i < count; i++ {
		x := origin.X + int(random.NextIntN(16))
		z := origin.Z + int(random.NextIntN(16))
		v5 := springMthNextInt(random, lo+inner, hi)
		v6 := springMthNextInt(random, lo, v5-1)
		y := springMthNextInt(random, lo, v6-1+inner)
		pos := worldgen.FeaturePosition{X: x, Y: y, Z: z}
		if hasMask {
			if !r.biomeAllowsMask(mask, pos) {
				continue
			}
		} else if !r.biomeAllowsFeature(set, cf.placedName, stage, pos) {
			continue
		}
		if err := r.placeNetherSpringFast(cf, pos); err != nil {
			return err
		}
	}
	return nil
}

func (r *decorationRegion) placeNetherSpringFast(cf *netherCompiledFeature, position worldgen.FeaturePosition) error {
	if !cf.springOK {
		return fmt.Errorf("world: spring state %q is not a known block state", cf.springCfg.State.Name)
	}
	valid := cf.springValid
	x, y, z := position.X, position.Y, position.Z
	up := r.getBlock(x, y+1, z)
	if int(up) >= totalBlockStates || !valid[up] {
		return nil
	}
	down := r.getBlock(x, y-1, z)
	if cf.springCfg.RequiresBlockBelow && (int(down) >= totalBlockStates || !valid[down]) {
		return nil
	}
	self := r.getBlock(x, y, z)
	if !isAirState(self) && (int(self) >= totalBlockStates || !valid[self]) {
		return nil
	}
	rock, holes := 0, 0
	// Check (-1,0,0), (1,0,0), (0,0,-1), (0,0,1), (0,-1,0) — down is already read above!
	if int(down) < totalBlockStates && valid[down] {
		rock++
	}
	if isAirState(down) {
		holes++
	}
	w := r.getBlock(x-1, y, z)
	if int(w) < totalBlockStates && valid[w] {
		rock++
	}
	if isAirState(w) {
		holes++
	}
	e := r.getBlock(x+1, y, z)
	if int(e) < totalBlockStates && valid[e] {
		rock++
	}
	if isAirState(e) {
		holes++
	}
	n := r.getBlock(x, y, z-1)
	if int(n) < totalBlockStates && valid[n] {
		rock++
	}
	if isAirState(n) {
		holes++
	}
	s := r.getBlock(x, y, z+1)
	if int(s) < totalBlockStates && valid[s] {
		rock++
	}
	if isAirState(s) {
		holes++
	}
	if rock != cf.springCfg.RockCount || holes != cf.springCfg.HoleCount {
		return nil
	}
	if r.setBlock(x, y, z, cf.springState) {
		r.recordScheduledSpring(x, y, z)
	}
	return nil
}

func (r *decorationRegion) placeNetherBasaltPillar(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) || isAirState(r.getBlock(pos.X, pos.Y+1, pos.Z)) {
		return false
	}
	minY := r.minY()
	maxYExcl := minY + r.worldHeight()
	cy := pos.Y
	north, south, west, east := true, true, true, true
	for isAirState(r.getBlock(pos.X, cy, pos.Z)) {
		if cy < minY || cy >= maxYExcl {
			return true
		}
		r.setBlock(pos.X, cy, pos.Z, StateBasalt)
		if north {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X, cy, pos.Z-1, StateBasalt)
			} else {
				north = false
			}
		}
		if south {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X, cy, pos.Z+1, StateBasalt)
			} else {
				south = false
			}
		}
		if west {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X-1, cy, pos.Z, StateBasalt)
			} else {
				west = false
			}
		}
		if east {
			if random.NextIntN(10) != 0 {
				r.setBlock(pos.X+1, cy, pos.Z, StateBasalt)
			} else {
				east = false
			}
		}
		cy--
	}
	cy++
	if random.NextBoolean() {
		r.setBlock(pos.X, cy, pos.Z-1, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X, cy, pos.Z+1, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X-1, cy, pos.Z, StateBasalt)
	}
	if random.NextBoolean() {
		r.setBlock(pos.X+1, cy, pos.Z, StateBasalt)
	}
	cy--

	for dx := -3; dx < 4; dx++ {
		for dz := -3; dz < 4; dz++ {
			mag := abs(dx) * abs(dz)
			if int(random.NextIntN(10)) >= 10-mag {
				continue
			}
			px, py, pz := pos.X+dx, cy, pos.Z+dz
			rem := 3
			for isAirState(r.getBlock(px, py-1, pz)) {
				py--
				rem--
				if rem <= 0 {
					break
				}
			}
			if !isAirState(r.getBlock(px, py-1, pz)) {
				r.setBlock(px, py, pz, StateBasalt)
			}
		}
	}
	return true
}

func deltaCannotReplaceBlock(st uint16) bool {
	nb := loadNetherBlocks()
	return int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st]
}

func deltaRegionIsClearFast(r *decorationRegion, nb *netherBlockIDs, x, y, z int, contentsIsLava bool, contentsHasOne bool, contentsSingle uint16, contentsName string) bool {
	if r.exclusive && r.boundsReady && y > r.cachedMinY && y+1 < r.cachedMaxY {
		lx, lz := x&15, z&15
		if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
			c := r.chunkAt(int32(x>>4), int32(z>>4))
			if c == nil {
				return false
			}
			st := c.getBlock(lx, y, lz)
			if contentsIsLava {
				if int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0 {
					return false
				}
			} else if contentsHasOne {
				if st == contentsSingle {
					return false
				}
			} else if blockNameEquals(st, contentsName) {
				return false
			}
			if int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st] {
				return false
			}
			if !isAirState(c.getBlock(lx, y+1, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx, y-1, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx, y, lz-1)) {
				return false
			}
			if isAirState(c.getBlock(lx, y, lz+1)) {
				return false
			}
			if isAirState(c.getBlock(lx-1, y, lz)) {
				return false
			}
			if isAirState(c.getBlock(lx+1, y, lz)) {
				return false
			}
			return true
		}
	}
	st := r.getBlock(x, y, z)
	if contentsIsLava {
		if int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0 {
			return false
		}
	} else if contentsHasOne {
		if st == contentsSingle {
			return false
		}
	} else if blockNameEquals(st, contentsName) {
		return false
	}
	if int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st] {
		return false
	}
	if !isAirState(r.getBlock(x, y+1, z)) {
		return false
	}
	if isAirState(r.getBlock(x, y-1, z)) {
		return false
	}
	if isAirState(r.getBlock(x, y, z-1)) {
		return false
	}
	if isAirState(r.getBlock(x, y, z+1)) {
		return false
	}
	if isAirState(r.getBlock(x-1, y, z)) {
		return false
	}
	if isAirState(r.getBlock(x+1, y, z)) {
		return false
	}
	return true
}

func deltaRegionIsClear(r *decorationRegion, x, y, z int, contentsBlockName string) bool {
	return deltaRegionIsClearFast(r, loadNetherBlocks(), x, y, z, contentsBlockName == "minecraft:lava", false, 0, contentsBlockName)
}

func (r *decorationRegion) placeNetherDeltaFeatureFast(nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	if !cf.deltaOK {
		return false
	}
	cfg := cf.deltaCfg
	spawnRim := random.NextDouble() < 0.9
	rimX, rimZ := 0, 0
	if spawnRim {
		rimX = cfg.RimSize.Sample(random)
		rimZ = cfg.RimSize.Sample(random)
	}
	hasRim := spawnRim && rimX != 0 && rimZ != 0
	radX := cfg.Size.Sample(random)
	radZ := cfg.Size.Sample(random)
	maxRad := max(radX, radZ)
	placed := false
	ox, oy, oz := pos.X, pos.Y, pos.Z
	contentsIsLava := cf.deltaContentsIsLava
	contentsHasOne := cf.deltaContentsHasOne
	contentsSingle := cf.deltaContentsSingle
	contentsName := cfg.Contents.Name
	contentsState := cf.deltaContentsState
	rimState := cf.deltaRimState

	// Inline withinManhattan(ox, oy, oz, radX, 0, radZ) stopping at dist <= maxRad.
	for dist := 0; dist <= maxRad; dist++ {
		limX := min(radX, dist)
		for dx := -limX; dx <= limX; dx++ {
			dz := dist - abs(dx)
			if dz > radZ {
				continue
			}
			px := ox + dx
			pz := oz + dz
			if deltaRegionIsClearFast(r, nb, px, oy, pz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
				if hasRim {
					placed = true
					r.setBlock(px, oy, pz, rimState)
				}
				ix, iz := px+rimX, pz+rimZ
				if deltaRegionIsClearFast(r, nb, ix, oy, iz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
					placed = true
					r.setBlock(ix, oy, iz, contentsState)
				}
			}
			if dz != 0 {
				pz = oz - dz
				if deltaRegionIsClearFast(r, nb, px, oy, pz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
					if hasRim {
						placed = true
						r.setBlock(px, oy, pz, rimState)
					}
					ix, iz := px+rimX, pz+rimZ
					if deltaRegionIsClearFast(r, nb, ix, oy, iz, contentsIsLava, contentsHasOne, contentsSingle, contentsName) {
						placed = true
						r.setBlock(ix, oy, iz, contentsState)
					}
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherDeltaFeature(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.DeltaFeatureConfig) bool {
	contentsState, ok := nameToStateID(cfg.Contents.Name, cfg.Contents.Properties)
	if !ok {
		return false
	}
	rimState, ok := nameToStateID(cfg.Rim.Name, cfg.Rim.Properties)
	if !ok {
		return false
	}
	cf := netherCompiledFeature{
		deltaCfg:            cfg,
		deltaContentsState:  contentsState,
		deltaRimState:       rimState,
		deltaContentsIsLava: cfg.Contents.Name == "minecraft:lava",
		deltaOK:             true,
	}
	return r.placeNetherDeltaFeatureFast(loadNetherBlocks(), random, pos, &cf)
}

func basaltColumnCannotPlaceOn(st uint16) bool {
	nb := loadNetherBlocks()
	return int(st) < len(nb.basaltCannotPlaceOn) && nb.basaltCannotPlaceOn[st]
}

func isLavaStateFast(st uint16) bool {
	return int(st) < totalBlockStates && stateSpecialTable[st]&specialLava != 0
}

func (r *decorationRegion) placeNetherBasaltColumnsFast(cache *netherFeatureCache, nb *netherBlockIDs, random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.BasaltColumnsFeatureConfig) bool {
	if !r.boundsReady {
		r.initBounds()
	}
	seaLevel := NetherDimensionType.SeaLevel
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	minYPlus1 := minY + 1
	maxY := maxYExcl - 1
	cannotPlaceOn := nb.basaltCannotPlaceOn
	cannotLen := len(cannotPlaceOn)

	st0 := r.getBlock(pos.X, pos.Y, pos.Z)
	if !(isAirState(st0) || (isLavaStateFast(st0) && pos.Y <= seaLevel)) {
		return false
	}
	below0 := r.getBlock(pos.X, pos.Y-1, pos.Z)
	if isAirState(below0) || (int(below0) < cannotLen && cannotPlaceOn[below0]) {
		return false
	}

	h := cfg.Height.Sample(random)
	clustered := random.NextFloat() < 0.9
	limit := min(h, 8)
	count := 15
	if clustered {
		limit = min(h, 5)
		count = 50
	}
	placed := false
	span := int32(2*limit + 1)
	exclusive := r.exclusive

	for i := 0; i < count; i++ {
		px := pos.X - limit + int(random.NextIntN(span))
		py := pos.Y + int(random.NextIntN(1))
		pz := pos.Z - limit + int(random.NextIntN(span))
		colH := h - (abs(px-pos.X) + abs(py-pos.Y) + abs(pz-pos.Z))
		if colH < 0 {
			continue
		}
		reach := cfg.Reach.Sample(random)
		for gz := pz - reach; gz <= pz+reach; gz++ {
			cz := int32(gz >> 4)
			lz := gz & 15
			dzSrc := cz - r.sourceZ
			inZ := dzSrc >= -1 && dzSrc <= 1
			for gx := px - reach; gx <= px+reach; gx++ {
				dist := abs(gx-px) + abs(gz-pz)
				cx := int32(gx >> 4)
				lx := gx & 15
				chunk := r.chunkAt(cx, cz)

				getCol := func(y int) uint16 {
					if y < minY || y >= maxYExcl || chunk == nil {
						return StateAir
					}
					if exclusive {
						return chunk.getBlock(lx, y, lz)
					}
					return chunk.GetBlock(lx, y, lz)
				}

				startSt := getCol(py)
				var sy int
				var ok bool
				if isAirState(startSt) || (isLavaStateFast(startSt) && py <= seaLevel) {
					// findSurface(gx, py, gz, dist)
					y := py
					d := dist
					curSt := startSt
					for y > minYPlus1 && d > 0 {
						d--
						belowSt := getCol(y - 1)
						if (isAirState(curSt) || (isLavaStateFast(curSt) && y <= seaLevel)) &&
							!isAirState(belowSt) && !(int(belowSt) < cannotLen && cannotPlaceOn[belowSt]) {
							sy, ok = y, true
							break
						}
						curSt = belowSt
						y--
					}
				} else {
					// findAir(gx, py, gz, dist)
					y := py
					d := dist
					curSt := startSt
					for y <= maxY && d > 0 {
						d--
						if int(curSt) < cannotLen && cannotPlaceOn[curSt] {
							break
						}
						if isAirState(curSt) {
							sy, ok = y, true
							break
						}
						y++
						if d > 0 && y <= maxY {
							curSt = getCol(y)
						}
					}
				}
				if !ok {
					continue
				}
				dxSrc := cx - r.sourceX
				canWrite := chunk != nil && inZ && dxSrc >= -1 && dxSrc <= 1
				rem := colH - dist/2
				cy := sy
				for rem >= 0 {
					st := getCol(cy)
					if isAirState(st) || (isLavaStateFast(st) && cy <= seaLevel) {
						if canWrite && cy >= minY && cy < maxYExcl {
							if r.hasSetBlockTrace && traceSetBlock(gx, cy, gz) {
								fmt.Printf("SETBLOCK (%d,%d,%d) -> %s by source (%d,%d)\n", gx, cy, gz, stateLabel(StateBasalt), r.sourceX, r.sourceZ)
								dumpTraceStack()
							}
							if len(chunk.blockEntities) != 0 {
								clearOverwrittenBlockEntity(chunk, gx, cy, gz, StateBasalt)
							}
							if exclusive {
								setChunkBlockExclusive(chunk, lx, cy, lz, StateBasalt)
							} else {
								chunk.SetBlock(lx, cy, lz, StateBasalt)
							}
						}
						cy++
						placed = true
					} else if cache != nil && int(st) < totalBlockStates && cache.isBasalt[st] {
						cy++
					} else if cache == nil && blockNameEquals(st, "minecraft:basalt") {
						cy++
					} else {
						break
					}
					rem--
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherBasaltColumns(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.BasaltColumnsFeatureConfig) bool {
	set, _ := worldgen.LoadFeatureSet()
	return r.placeNetherBasaltColumnsFast(getNetherFeatureCache(set), loadNetherBlocks(), random, pos, cfg)
}
