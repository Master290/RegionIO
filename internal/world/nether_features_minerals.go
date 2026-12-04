package world

import (
	"math"

	"regionio/internal/worldgen"
)

func (r *decorationRegion) placeNetherReplaceBlobsFast(random worldgen.RandomSource, pos worldgen.FeaturePosition, cf *netherCompiledFeature) bool {
	if !cf.replaceOK {
		return false
	}
	if !r.boundsReady {
		r.initBounds()
	}
	cfg := cf.replaceBlobsCfg
	replaceState := cf.replaceState
	targetHasOne := cf.replaceTargetHasOne
	targetSingle := cf.replaceTargetSingle
	targetName := cfg.Target.Name

	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	minYPlus1 := minY + 1
	maxY := maxYExcl - 1
	cy := min(max(pos.Y, minYPlus1), maxY)

	// Column search down from cy using single chunk lookup.
	colChunk := r.chunkAt(int32(pos.X>>4), int32(pos.Z>>4))
	if colChunk == nil {
		return false
	}
	lx, lz := pos.X&15, pos.Z&15
	exclusive := r.exclusive
	found := false
	for cy > minYPlus1 {
		var st uint16
		if exclusive {
			st = colChunk.getBlock(lx, cy, lz)
		} else {
			st = colChunk.GetBlock(lx, cy, lz)
		}
		if targetHasOne {
			if st == targetSingle {
				found = true
				break
			}
		} else if blockNameEquals(st, targetName) {
			found = true
			break
		}
		cy--
	}
	if !found {
		return false
	}
	rx := cfg.Radius.Sample(random)
	ry := cfg.Radius.Sample(random)
	rz := cfg.Radius.Sample(random)
	maxR := max(rx, max(ry, rz))
	placed := false
	ox, oy, oz := pos.X, cy, pos.Z

	// Inline withinManhattan(ox, oy, oz, rx, ry, rz) stopping at dist <= maxR.
	for dist := 0; dist <= maxR; dist++ {
		limX := min(rx, dist)
		for dx := -limX; dx <= limX; dx++ {
			remX := dist - abs(dx)
			limY := min(ry, remX)
			px := ox + dx
			for dy := -limY; dy <= limY; dy++ {
				dz := remX - abs(dy)
				if dz > rz {
					continue
				}
				py := oy + dy
				if py < minY || py >= maxYExcl {
					continue
				}
				pz := oz + dz
				st := r.getBlock(px, py, pz)
				if targetHasOne {
					if st == targetSingle {
						r.setBlock(px, py, pz, replaceState)
						placed = true
					}
				} else if blockNameEquals(st, targetName) {
					r.setBlock(px, py, pz, replaceState)
					placed = true
				}
				if dz != 0 {
					pz = oz - dz
					st = r.getBlock(px, py, pz)
					if targetHasOne {
						if st == targetSingle {
							r.setBlock(px, py, pz, replaceState)
							placed = true
						}
					} else if blockNameEquals(st, targetName) {
						r.setBlock(px, py, pz, replaceState)
						placed = true
					}
				}
			}
		}
	}
	return placed
}

func (r *decorationRegion) placeNetherReplaceBlobs(random worldgen.RandomSource, pos worldgen.FeaturePosition, cfg worldgen.ReplaceBlobsFeatureConfig) bool {
	replaceState, ok := nameToStateID(cfg.State.Name, cfg.State.Properties)
	if !ok {
		return false
	}
	stateByIDOnce.Do(buildStateTable)
	cf := netherCompiledFeature{
		replaceBlobsCfg: cfg,
		replaceState:    replaceState,
		replaceOK:       true,
	}
	if ids := idsByName[cfg.Target.Name]; len(ids) == 1 {
		cf.replaceTargetSingle = ids[0]
		cf.replaceTargetHasOne = true
	}
	return r.placeNetherReplaceBlobsFast(random, pos, &cf)
}

func (r *decorationRegion) placeNetherGlowstoneBlobFast(cache *netherFeatureCache, random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	if !isAirState(r.getBlock(pos.X, pos.Y, pos.Z)) {
		return false
	}
	above := r.getBlock(pos.X, pos.Y+1, pos.Z)
	isBasalt := false
	if cache != nil && int(above) < totalBlockStates {
		isBasalt = cache.isBasalt[above]
	} else {
		isBasalt = blockNameEquals(above, "minecraft:basalt")
	}
	if above != StateNetherrack && !isBasalt && above != StateBlackstone {
		return false
	}
	r.setBlock(pos.X, pos.Y, pos.Z, StateGlowstone)
	exclusive := r.exclusive && r.boundsReady
	minY := r.cachedMinY
	maxYExcl := r.cachedMaxY
	for i := 0; i < 1500; i++ {
		px := pos.X + int(random.NextIntN(8)) - int(random.NextIntN(8))
		py := pos.Y - int(random.NextIntN(12))
		pz := pos.Z + int(random.NextIntN(8)) - int(random.NextIntN(8))
		if exclusive && py > minY && py+1 < maxYExcl {
			lx, lz := px&15, pz&15
			if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
				c := r.chunkAt(int32(px>>4), int32(pz>>4))
				if c == nil || !isAirState(c.getBlock(lx, py, lz)) {
					continue
				}
				neighbors := 0
				if c.getBlock(lx, py-1, lz) == StateGlowstone {
					neighbors++
				}
				if c.getBlock(lx, py+1, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx, py, lz-1) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx, py, lz+1) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx-1, py, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors <= 1 && c.getBlock(lx+1, py, lz) == StateGlowstone {
					neighbors++
				}
				if neighbors == 1 {
					r.setBlock(px, py, pz, StateGlowstone)
				}
				continue
			}
		}
		if !isAirState(r.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		if r.getBlock(px, py-1, pz) == StateGlowstone {
			neighbors++
		}
		if r.getBlock(px, py+1, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px, py, pz-1) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px, py, pz+1) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px-1, py, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors <= 1 && r.getBlock(px+1, py, pz) == StateGlowstone {
			neighbors++
		}
		if neighbors == 1 {
			r.setBlock(px, py, pz, StateGlowstone)
		}
	}
	return true
}

func (r *decorationRegion) placeNetherGlowstoneBlob(random worldgen.RandomSource, pos worldgen.FeaturePosition) bool {
	set, _ := worldgen.LoadFeatureSet()
	return r.placeNetherGlowstoneBlobFast(getNetherFeatureCache(set), random, pos)
}

func (r *decorationRegion) netherOreExposedToAir(x, y, z int) bool {
	if r.exclusive && r.boundsReady && y > r.cachedMinY && y+1 < r.cachedMaxY {
		lx, lz := x&15, z&15
		if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
			c := r.chunkAt(int32(x>>4), int32(z>>4))
			if c == nil {
				return true
			}
			return isAirState(c.getBlock(lx+1, y, lz)) ||
				isAirState(c.getBlock(lx-1, y, lz)) ||
				isAirState(c.getBlock(lx, y+1, lz)) ||
				isAirState(c.getBlock(lx, y-1, lz)) ||
				isAirState(c.getBlock(lx, y, lz+1)) ||
				isAirState(c.getBlock(lx, y, lz-1))
		}
	}
	return isAirState(r.getBlock(x+1, y, z)) ||
		isAirState(r.getBlock(x-1, y, z)) ||
		isAirState(r.getBlock(x, y+1, z)) ||
		isAirState(r.getBlock(x, y-1, z)) ||
		isAirState(r.getBlock(x, y, z+1)) ||
		isAirState(r.getBlock(x, y, z-1))
}

func (r *decorationRegion) netherOreHeightGate(originX, originY, originZ, size int) bool {
	extent := float64(size) / 8.0
	cols := int(math.Ceil(extent))
	span := int(math.Ceil((float64(size)/16.0*2.0 + 1.0) / 2.0))
	minX := originX - cols - span
	minY := originY - 2 - span
	minZ := originZ - cols - span
	maxX := minX + 2*(cols+span)
	maxZ := minZ + 2*(cols+span)
	defaultMinY := r.minY()
	for x := minX; x <= maxX; x++ {
		cx := int32(x >> 4)
		lx := x & 15
		for z := minZ; z <= maxZ; z++ {
			frozen := r.topYAt(cx, int32(z>>4))
			height := defaultMinY
			if frozen != nil {
				height = int(frozen.floor[(z&15)*16+lx])
			}
			if minY <= height {
				return true
			}
		}
	}
	return false
}

func (r *decorationRegion) placeNetherOreEllipsoid(random worldgen.RandomSource, originX, originY, originZ, size int, discard float64, targets []netherCompiledOreTarget, visitedScratch *[256]uint64, sphereScratch *[64]oreSphere) {
	setup := drawOreVeinSetup(random, originX, originY, originZ, size)
	if !r.netherOreHeightGate(originX, originY, originZ, size) {
		return
	}
	var spheres []oreSphere
	if sphereScratch != nil {
		spheres = buildOreSpheresInto(random, setup, sphereScratch[:0])
	} else {
		spheres = buildOreSpheresFrom(random, setup)
	}

	const maxBitsetWords = 256
	boxMinX, boxMaxX := math.MaxInt, math.MinInt
	boxMinY, boxMaxY := math.MaxInt, math.MinInt
	boxMinZ, boxMaxZ := math.MaxInt, math.MinInt
	hasValid := false
	for _, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		hasValid = true
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		if minX < boxMinX {
			boxMinX = minX
		}
		if maxX > boxMaxX {
			boxMaxX = maxX
		}
		if minY < boxMinY {
			boxMinY = minY
		}
		if maxY > boxMaxY {
			boxMaxY = maxY
		}
		if minZ < boxMinZ {
			boxMinZ = minZ
		}
		if maxZ > boxMaxZ {
			boxMaxZ = maxZ
		}
	}
	if !hasValid {
		return
	}

	if !r.boundsReady {
		r.initBounds()
	}
	rMinY := r.cachedMinY
	rMaxYExcl := r.cachedMaxY
	fastChunk := r.exclusive && r.uniformBounds && !r.hasSetBlockTrace
	singleTarget := len(targets) == 1
	var t0 netherCompiledOreTarget
	if singleTarget {
		t0 = targets[0]
	}
	t0State := t0.state
	t0HasSingle := t0.hasSingle
	t0Single := t0.singleState
	t0Table := t0.table
	t0PostProcess := singleTarget && (t0State == StateMagmaBlock || t0State == StateSoulSand)
	netherReg := r.netherRegion

	spanX := boxMaxX - boxMinX + 1
	spanY := boxMaxY - boxMinY + 1
	spanZ := boxMaxZ - boxMinZ + 1
	totalCells := spanX * spanY * spanZ
	if totalCells > 0 && totalCells <= maxBitsetWords*64 {
		visitedBits := visitedScratch
		if visitedBits == nil {
			visitedBits = new([maxBitsetWords]uint64)
		} else {
			words := (totalCells + 63) >> 6
			clear(visitedBits[:words])
		}
		srcMinX, srcMaxX := r.sourceX-1, r.sourceX+1
		srcMinZ, srcMaxZ := r.sourceZ-1, r.sourceZ+1

		for _, sphere := range spheres {
			rad := sphere.radius
			if rad < 0 {
				continue
			}
			sx, sy, sz := sphere.x, sphere.y, sphere.z
			minX, maxX := int(math.Floor(sx-rad)), int(math.Floor(sx+rad))
			minY, maxY := int(math.Floor(sy-rad)), int(math.Floor(sy+rad))
			minZ, maxZ := int(math.Floor(sz-rad)), int(math.Floor(sz+rad))
			if minY < rMinY {
				minY = rMinY
			}
			if maxY >= rMaxYExcl {
				maxY = rMaxYExcl - 1
			}
			if minY > maxY {
				continue
			}
			useSqrtY := maxY-minY > 4
			useSqrtZ := maxZ-minZ > 4
			for x := minX; x <= maxX; x++ {
				dx := (float64(x) + 0.5 - sx) / rad
				dx2 := dx * dx
				if dx2 >= 1 {
					continue
				}
				xBase := (x - boxMinX) * spanY
				cx := int32(x >> 4)
				lx := x & 15
				inX := cx >= srcMinX && cx <= srcMaxX

				yLo, yHi := minY, maxY
				if useSqrtY {
					halfY := math.Sqrt(1.0-dx2) * rad
					if lo := int(math.Floor(sy-halfY-0.5)) - 1; lo > yLo {
						yLo = lo
					}
					if hi := int(math.Ceil(sy+halfY-0.5)) + 1; hi < yHi {
						yHi = hi
					}
				}
				for y := yLo; y <= yHi; y++ {
					dy := (float64(y) + 0.5 - sy) / rad
					dxy2 := dx2 + dy*dy
					if dxy2 >= 1 {
						continue
					}
					xyBase := (xBase + (y - boxMinY)) * spanZ
					si := (y - MinY) >> 4
					ly := y & 15
					lyOff := ly<<8 | lx

					zLo, zHi := minZ, maxZ
					safeZLo, safeZHi := maxZ+1, minZ-1
					if useSqrtZ {
						halfZ := math.Sqrt(1.0-dxy2) * rad
						if lo := int(math.Floor(sz-halfZ-0.5)) - 1; lo > zLo {
							zLo = lo
						}
						if hi := int(math.Ceil(sz+halfZ-0.5)) + 1; hi < zHi {
							zHi = hi
						}
						safeZLo = zLo + 2
						safeZHi = zHi - 2
					}

					var lastCZ int32 = math.MinInt32
					var lastChunk *Chunk
					var lastSec *[sectionVol]uint16

					for z := zLo; z <= zHi; z++ {
						if z < safeZLo || z > safeZHi {
							dz := (float64(z) + 0.5 - sz) / rad
							if dxy2+dz*dz >= 1 {
								continue
							}
						}
						idx := xyBase + (z - boxMinZ)
						word, mask := idx>>6, uint64(1)<<(uint(idx)&63)
						if visitedBits[word]&mask != 0 {
							continue
						}
						visitedBits[word] |= mask

						if fastChunk && singleTarget {
							cz := int32(z >> 4)
							if cz != lastCZ {
								lastCZ = cz
								lastChunk = r.chunkAt(cx, cz)
								if lastChunk != nil {
									lastSec = lastChunk.sections[si]
								} else {
									lastSec = nil
								}
							}
							var current uint16
							cellIdx := lyOff | (z&15)<<4
							if lastSec != nil {
								current = lastSec[cellIdx]
							}
							if t0HasSingle {
								if current != t0Single {
									continue
								}
							} else if int(current) >= totalBlockStates || !t0Table[current] {
								continue
							}
							if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
								continue
							}
							if !inX || cz < srcMinZ || cz > srcMaxZ || lastChunk == nil {
								continue
							}
							if len(lastChunk.blockEntities) != 0 {
								clearOverwrittenBlockEntity(lastChunk, x, y, z, t0State)
							}
							if lastSec == nil {
								if t0State != StateAir {
									lastSec = new([sectionVol]uint16)
									lastChunk.sections[si] = lastSec
									lastSec[cellIdx] = t0State
									lastChunk.lightReady = false
									lastChunk.lightValidated = false
								}
							} else if lastSec[cellIdx] != t0State {
								lastSec[cellIdx] = t0State
								lastChunk.lightReady = false
								lastChunk.lightValidated = false
							}
							if t0PostProcess {
								if !netherReg {
									r.markForPostProcessing(x, y+1, z)
								} else {
									var above uint16
									if ly < 15 && lastSec != nil {
										above = lastSec[cellIdx+256]
									} else {
										above = r.getBlock(x, y+1, z)
									}
									if int(above) < totalBlockStates && decorPostProcessKind[above] != ppKindNone {
										r.markForPostProcessing(x, y+1, z)
									}
								}
							}
							continue
						}

						current := r.getBlock(x, y, z)
						if singleTarget {
							if (t0HasSingle && current == t0Single) || (!t0HasSingle && int(current) < totalBlockStates && t0Table[current]) {
								if shouldSkipAirCheck(random, discard) || !r.netherOreExposedToAir(x, y, z) {
									r.setBlock(x, y, z, t0State)
								}
							}
						} else {
							for i := range targets {
								if !targets[i].matches(current) {
									continue
								}
								if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
									continue
								}
								r.setBlock(x, y, z, targets[i].state)
								break
							}
						}
					}
				}
			}
		}
		return
	}

	visited := make(map[[3]int]bool)
	for _, sphere := range spheres {
		if sphere.radius < 0 {
			continue
		}
		minX, maxX := int(math.Floor(sphere.x-sphere.radius)), int(math.Floor(sphere.x+sphere.radius))
		minY, maxY := int(math.Floor(sphere.y-sphere.radius)), int(math.Floor(sphere.y+sphere.radius))
		minZ, maxZ := int(math.Floor(sphere.z-sphere.radius)), int(math.Floor(sphere.z+sphere.radius))
		if minY < rMinY {
			minY = rMinY
		}
		if maxY >= rMaxYExcl {
			maxY = rMaxYExcl - 1
		}
		for x := minX; x <= maxX; x++ {
			dx := (float64(x) + 0.5 - sphere.x) / sphere.radius
			dx2 := dx * dx
			if dx2 >= 1 {
				continue
			}
			for y := minY; y <= maxY; y++ {
				dy := (float64(y) + 0.5 - sphere.y) / sphere.radius
				dxy2 := dx2 + dy*dy
				if dxy2 >= 1 {
					continue
				}
				for z := minZ; z <= maxZ; z++ {
					dz := (float64(z) + 0.5 - sphere.z) / sphere.radius
					position := [3]int{x, y, z}
					if dxy2+dz*dz >= 1 || visited[position] {
						continue
					}
					visited[position] = true
					current := r.getBlock(x, y, z)
					for i := range targets {
						if !targets[i].matches(current) {
							continue
						}
						if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(x, y, z) {
							continue
						}
						r.setBlock(x, y, z, targets[i].state)
						break
					}
				}
			}
		}
	}
}

func javaMathRoundFloat(f float32) int {
	return int(math.Floor(float64(f) + 0.5))
}

func (r *decorationRegion) placeNetherScatteredOreFast(random worldgen.RandomSource, pos worldgen.FeaturePosition, size int, discard float64, targets []netherCompiledOreTarget) bool {
	count := int(random.NextIntN(int32(size + 1)))
	for i := 0; i < count; i++ {
		dist := min(i, 7)
		px := pos.X + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		py := pos.Y + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		pz := pos.Z + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		current := r.getBlock(px, py, pz)
		for j := range targets {
			if !targets[j].matches(current) {
				continue
			}
			if !shouldSkipAirCheck(random, discard) && r.netherOreExposedToAir(px, py, pz) {
				continue
			}
			r.setBlock(px, py, pz, targets[j].state)
			break
		}
	}
	return true
}

func (r *decorationRegion) placeNetherScatteredOre(random worldgen.RandomSource, pos worldgen.FeaturePosition, size int, discard float64, targets []resolvedOreTarget) bool {
	count := int(random.NextIntN(int32(size + 1)))
	for i := 0; i < count; i++ {
		dist := min(i, 7)
		px := pos.X + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		py := pos.Y + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		pz := pos.Z + javaMathRoundFloat((random.NextFloat()-random.NextFloat())*float32(dist))
		current := r.getBlock(px, py, pz)
		for _, target := range targets {
			if !canPlaceOreBlock(current, target, discard, random, func() bool {
				return r.netherOreExposedToAir(px, py, pz)
			}) {
				continue
			}
			r.setBlock(px, py, pz, target.state)
			break
		}
	}
	return true
}
