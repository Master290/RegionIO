package world

import (
	"math"

	"regionio/internal/worldgen"
)

// ---- Nether Features -------------------------------------------------------

type netherRegion struct {
	centerX, centerZ int32
	single           *Chunk
	chunks           [3][3]*Chunk
	biomes           [3][3]*[16][16]string
	chunkMap         map[[2]int32]*Chunk
}

func singleChunkNetherRegion(c *Chunk) *netherRegion {
	return &netherRegion{single: c}
}

func (r *netherRegion) getBlock(x, y, z int) uint16 {
	if y < netherMinY || y >= netherHeight {
		return StateAir
	}
	if r.single != nil {
		return getNetherBlock(r.single, x, y, z)
	}
	if r.chunkMap != nil {
		c := r.chunkMap[[2]int32{int32(x >> 4), int32(z >> 4)}]
		if c == nil {
			return StateAir
		}
		return c.GetBlock(x&15, y, z&15)
	}
	ix := int(int32(x>>4) - r.centerX + 1)
	iz := int(int32(z>>4) - r.centerZ + 1)
	if uint(ix) >= 3 || uint(iz) >= 3 {
		return StateAir
	}
	c := r.chunks[ix][iz]
	if c == nil {
		return StateAir
	}
	return c.GetBlock(x&15, y, z&15)
}

func (r *netherRegion) setBlock(x, y, z int, state uint16) {
	if y < netherMinY || y >= netherHeight {
		return
	}
	if r.single != nil {
		setNetherBlock(r.single, x, y, z, state)
		return
	}
	if r.chunkMap != nil {
		c := r.chunkMap[[2]int32{int32(x >> 4), int32(z >> 4)}]
		if c == nil {
			return
		}
		c.setBlockRaw(x&15, y, z&15, state)
		return
	}
	ix := int(int32(x>>4) - r.centerX + 1)
	iz := int(int32(z>>4) - r.centerZ + 1)
	if uint(ix) >= 3 || uint(iz) >= 3 {
		return
	}
	c := r.chunks[ix][iz]
	if c == nil {
		return
	}
	c.setBlockRaw(x&15, y, z&15, state)
}

func getNetherBlock(c *Chunk, x, y, z int) uint16 {
	if y < netherMinY || y >= netherHeight || c == nil {
		return StateAir
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return StateAir
	}
	return c.GetBlock(lx, y, lz)
}

func setNetherBlock(c *Chunk, x, y, z int, state uint16) {
	if y < netherMinY || y >= netherHeight || c == nil {
		return
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return
	}
	c.setBlockRaw(lx, y, lz, state)
}

func sampleUniformInt(r worldgen.RandomSource, minInclusive, maxInclusive int) int {
	if maxInclusive <= minInclusive {
		return minInclusive
	}
	return minInclusive + int(r.NextIntN(int32(maxInclusive-minInclusive+1)))
}

// PlaceBasaltPillar ports BasaltPillarFeature.place.
func PlaceBasaltPillar(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeBasaltPillarRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeBasaltPillarRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) || isNetherAir(reg.getBlock(x, y+1, z)) {
		return false
	}
	py := y
	placeN, placeS, placeW, placeE := true, true, true, true
	for isNetherAir(reg.getBlock(x, py, z)) {
		if py < netherMinY || py >= netherHeight {
			return true
		}
		reg.setBlock(x, py, z, StateBasalt)
		if placeN {
			placeN = basaltPlaceHangOff(reg, r, x, py, z-1)
		}
		if placeS {
			placeS = basaltPlaceHangOff(reg, r, x, py, z+1)
		}
		if placeW {
			placeW = basaltPlaceHangOff(reg, r, x-1, py, z)
		}
		if placeE {
			placeE = basaltPlaceHangOff(reg, r, x+1, py, z)
		}
		py--
	}
	py++
	basaltPlaceBaseHangOff(reg, r, x, py, z-1)
	basaltPlaceBaseHangOff(reg, r, x, py, z+1)
	basaltPlaceBaseHangOff(reg, r, x-1, py, z)
	basaltPlaceBaseHangOff(reg, r, x+1, py, z)
	py--

	for dx := -3; dx < 4; dx++ {
		for dz := -3; dz < 4; dz++ {
			prob := abs(dx) * abs(dz)
			if int(r.NextIntN(10)) >= 10-prob {
				continue
			}
			bx, by, bz := x+dx, py, z+dz
			steps := 3
			for isNetherAir(reg.getBlock(bx, by-1, bz)) {
				by--
				steps--
				if steps <= 0 {
					break
				}
			}
			if !isNetherAir(reg.getBlock(bx, by-1, bz)) {
				reg.setBlock(bx, by, bz, StateBasalt)
			}
		}
	}
	return true
}

func basaltPlaceBaseHangOff(reg *netherRegion, r worldgen.RandomSource, x, y, z int) {
	if r.NextBoolean() {
		reg.setBlock(x, y, z, StateBasalt)
	}
}

func basaltPlaceHangOff(reg *netherRegion, r worldgen.RandomSource, x, y, z int) bool {
	if r.NextIntN(10) != 0 {
		reg.setBlock(x, y, z, StateBasalt)
		return true
	}
	return false
}

// PlaceDeltaFeature ports DeltaFeature.place.
func PlaceDeltaFeature(c *Chunk, x, y, z int, r worldgen.RandomSource, contents, rim uint16, sizeMin, sizeMax, rimMin, rimMax int) bool {
	return placeDeltaFeatureRegion(singleChunkNetherRegion(c), x, y, z, r, contents, rim, sizeMin, sizeMax, rimMin, rimMax)
}

func placeDeltaFeatureRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, contents, rim uint16, sizeMin, sizeMax, rimMin, rimMax int) bool {
	placed := false
	hasRim := r.NextDouble() < 0.9
	rimX, rimZ := 0, 0
	if hasRim {
		rimX = sampleUniformInt(r, rimMin, rimMax)
		rimZ = sampleUniformInt(r, rimMin, rimMax)
	}
	placeRim := hasRim && rimX != 0 && rimZ != 0
	rx := sampleUniformInt(r, sizeMin, sizeMax)
	rz := sampleUniformInt(r, sizeMin, sizeMax)
	maxR := max(rx, rz)

	withinManhattan(x, y, z, rx, 0, rz, func(px, py, pz, dist int) bool {
		if dist > maxR {
			return false
		}
		if deltaIsClear(reg, px, py, pz, contents) {
			if placeRim {
				placed = true
				reg.setBlock(px, py, pz, rim)
			}
			cx, cy, cz := px+rimX, py, pz+rimZ
			if deltaIsClear(reg, cx, cy, cz, contents) {
				placed = true
				reg.setBlock(cx, cy, cz, contents)
			}
		}
		return true
	})
	return placed
}

func deltaCannotReplace(st uint16) bool {
	if st == StateBedrock {
		return true
	}
	nb := loadNetherBlocks()
	return int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st]
}

func deltaIsClear(reg *netherRegion, x, y, z int, contents uint16) bool {
	st := reg.getBlock(x, y, z)
	if st == contents || deltaCannotReplace(st) {
		return false
	}
	// Must have air directly above and non-air in all 5 other directions.
	if !isNetherAir(reg.getBlock(x, y+1, z)) {
		return false
	}
	if isNetherAir(reg.getBlock(x, y-1, z)) ||
		isNetherAir(reg.getBlock(x, y, z-1)) ||
		isNetherAir(reg.getBlock(x, y, z+1)) ||
		isNetherAir(reg.getBlock(x-1, y, z)) ||
		isNetherAir(reg.getBlock(x+1, y, z)) {
		return false
	}
	return true
}

// withinManhattan iterates positions in the exact order of BlockPos.withinManhattan.
func withinManhattan(ox, oy, oz, maxX, maxY, maxZ int, fn func(x, y, z, dist int) bool) {
	maxDist := maxX + maxY + maxZ
	for dist := 0; dist <= maxDist; dist++ {
		limX := min(maxX, dist)
		for dx := -limX; dx <= limX; dx++ {
			limY := min(maxY, dist-abs(dx))
			for dy := -limY; dy <= limY; dy++ {
				dz := dist - abs(dx) - abs(dy)
				if dz > maxZ {
					continue
				}
				if !fn(ox+dx, oy+dy, oz+dz, dist) {
					return
				}
				if dz != 0 {
					if !fn(ox+dx, oy+dy, oz-dz, dist) {
						return
					}
				}
			}
		}
	}
}

// PlaceBasaltColumns ports BasaltColumnsFeature.place.
func PlaceBasaltColumns(c *Chunk, x, y, z int, r worldgen.RandomSource, reachMin, reachMax, heightMin, heightMax int) bool {
	return placeBasaltColumnsRegion(singleChunkNetherRegion(c), x, y, z, r, reachMin, reachMax, heightMin, heightMax)
}

func placeBasaltColumnsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, reachMin, reachMax, heightMin, heightMax int) bool {
	seaLevel := NetherDimensionType.SeaLevel
	if !basaltCanPlaceAt(reg, seaLevel, x, y, z) {
		return false
	}
	h := sampleUniformInt(r, heightMin, heightMax)
	clustered := r.NextFloat() < 0.9
	reach := min(h, 8)
	count := 15
	if clustered {
		reach = min(h, 5)
		count = 50
	}
	placed := false
	span := int32(2*reach + 1)
	for i := 0; i < count; i++ {
		px := x - reach + int(r.NextIntN(span))
		py := y + int(r.NextIntN(1))
		pz := z - reach + int(r.NextIntN(span))
		colH := h - (abs(px-x) + abs(py-y) + abs(pz-z))
		if colH >= 0 {
			colReach := sampleUniformInt(r, reachMin, reachMax)
			if basaltPlaceColumn(reg, seaLevel, px, py, pz, colH, colReach) {
				placed = true
			}
		}
	}
	return placed
}

func basaltPlaceColumn(reg *netherRegion, seaLevel, x, y, z, colH, reach int) bool {
	placed := false
	for pz := z - reach; pz <= z+reach; pz++ {
		for px := x - reach; px <= x+reach; px++ {
			dist := abs(px-x) + abs(pz-z)
			var sy int
			var ok bool
			if basaltIsAirOrLavaOcean(reg, seaLevel, px, y, pz) {
				sy, ok = basaltFindSurface(reg, seaLevel, px, y, pz, dist)
			} else {
				sy, ok = basaltFindAir(reg, px, y, pz, dist)
			}
			if !ok {
				continue
			}
			rem := colH - dist/2
			cy := sy
			for rem >= 0 {
				if basaltIsAirOrLavaOcean(reg, seaLevel, px, cy, pz) {
					reg.setBlock(px, cy, pz, StateBasalt)
					cy++
					placed = true
				} else if reg.getBlock(px, cy, pz) == StateBasalt {
					cy++
				} else {
					break
				}
				rem--
			}
		}
	}
	return placed
}

func basaltFindSurface(reg *netherRegion, seaLevel, x, y, z, limit int) (int, bool) {
	for y > netherMinY+1 && limit > 0 {
		limit--
		if basaltCanPlaceAt(reg, seaLevel, x, y, z) {
			return y, true
		}
		y--
	}
	return 0, false
}

func basaltFindAir(reg *netherRegion, x, y, z, limit int) (int, bool) {
	for y <= netherHeight-1 && limit > 0 {
		limit--
		st := reg.getBlock(x, y, z)
		if basaltCannotPlaceOn(st) {
			return 0, false
		}
		if isNetherAir(st) {
			return y, true
		}
		y++
	}
	return 0, false
}

func basaltCanPlaceAt(reg *netherRegion, seaLevel, x, y, z int) bool {
	if !basaltIsAirOrLavaOcean(reg, seaLevel, x, y, z) {
		return false
	}
	below := reg.getBlock(x, y-1, z)
	return !isNetherAir(below) && !basaltCannotPlaceOn(below)
}

func basaltIsAirOrLavaOcean(reg *netherRegion, seaLevel, x, y, z int) bool {
	st := reg.getBlock(x, y, z)
	return isNetherAir(st) || (st == StateLava && y <= seaLevel)
}

func basaltCannotPlaceOn(st uint16) bool {
	if st == StateLava || st == StateBedrock || st == StateMagmaBlock || st == StateSoulSand {
		return true
	}
	nb := loadNetherBlocks()
	return int(st) < len(nb.basaltCannotPlaceOn) && nb.basaltCannotPlaceOn[st]
}

// PlaceReplaceBlobs ports ReplaceBlobsFeature.place.
func PlaceReplaceBlobs(c *Chunk, x, y, z int, r worldgen.RandomSource, targetState, replaceState uint16, radiusMin, radiusMax int) bool {
	return placeReplaceBlobsRegion(singleChunkNetherRegion(c), x, y, z, r, targetState, replaceState, radiusMin, radiusMax)
}

func placeReplaceBlobsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, targetState, replaceState uint16, radiusMin, radiusMax int) bool {
	cy := min(max(y, netherMinY+1), netherHeight-1)
	found := false
	for cy > netherMinY+1 {
		if reg.getBlock(x, cy, z) == targetState {
			found = true
			break
		}
		cy--
	}
	if !found {
		return false
	}
	rx := sampleUniformInt(r, radiusMin, radiusMax)
	ry := sampleUniformInt(r, radiusMin, radiusMax)
	rz := sampleUniformInt(r, radiusMin, radiusMax)
	maxR := max(rx, max(ry, rz))
	placed := false
	withinManhattan(x, cy, z, rx, ry, rz, func(px, py, pz, dist int) bool {
		if dist > maxR {
			return false
		}
		if reg.getBlock(px, py, pz) == targetState {
			reg.setBlock(px, py, pz, replaceState)
			placed = true
		}
		return true
	})
	return placed
}

// PlaceGlowstoneBlob ports GlowstoneFeature.place.
func PlaceGlowstoneBlob(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeGlowstoneBlobRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeGlowstoneBlobRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	above := reg.getBlock(x, y+1, z)
	if above != StateNetherrack && above != StateBasalt && above != StateBlackstone {
		return false
	}
	reg.setBlock(x, y, z, StateGlowstone)
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for i := 0; i < 1500; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y - int(r.NextIntN(12))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		for _, d := range dirs {
			if reg.getBlock(px+d[0], py+d[1], pz+d[2]) == StateGlowstone {
				neighbors++
				if neighbors > 1 {
					break
				}
			}
		}
		if neighbors == 1 {
			reg.setBlock(px, py, pz, StateGlowstone)
		}
	}
	return true
}

// PlaceNetherLargeDripstone ports LargeDripstoneFeature.place for Nether caverns
// across a chunk or 3x3 netherRegion.
func PlaceNetherLargeDripstone(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeNetherLargeDripstoneRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeNetherLargeDripstoneRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	dripstoneState, ok := nameToStateID("minecraft:dripstone_block", nil)
	if !ok {
		dripstoneState = StateBasalt
	}
	isBase := func(st uint16) bool {
		return st == StateNetherrack || st == StateBasalt || st == StateBlackstone || st == dripstoneState
	}
	ceiling, hasCeiling := 0, false
	for cy := y + 1; cy < min(netherHeight-1, y+30); cy++ {
		st := reg.getBlock(x, cy, z)
		if !isNetherAir(st) {
			if isBase(st) {
				ceiling, hasCeiling = cy, true
			}
			break
		}
	}
	floor, hasFloor := 0, false
	for fy := y - 1; fy > max(netherMinY, y-30); fy-- {
		st := reg.getBlock(x, fy, z)
		if !isNetherAir(st) {
			if isBase(st) || st == StateLava {
				floor, hasFloor = fy, true
			}
			break
		}
	}
	if !hasCeiling || !hasFloor || ceiling-floor-1 < 4 {
		return false
	}
	rangeH := ceiling - floor - 1
	maxRad := min(max(int(float32(rangeH)*0.33), 3), 19)
	radius := 3 + int(r.NextIntN(int32(maxRad-3+1)))
	placed := false
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			dist := math.Sqrt(float64(dx*dx + dz*dz))
			if dist > float64(radius) {
				continue
			}
			colH := max(1, int(float64(rangeH)*0.4*(1.0-dist/float64(radius+1))))
			for i := 0; i < colH; i++ {
				if isNetherAir(reg.getBlock(x+dx, ceiling-1-i, z+dz)) {
					reg.setBlock(x+dx, ceiling-1-i, z+dz, dripstoneState)
					placed = true
				}
				if isNetherAir(reg.getBlock(x+dx, floor+1+i, z+dz)) {
					reg.setBlock(x+dx, floor+1+i, z+dz, dripstoneState)
					placed = true
				}
			}
		}
	}
	return placed
}

// PlaceWeepingVines ports WeepingVinesFeature.place.
func PlaceWeepingVines(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeWeepingVinesRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeWeepingVinesRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	above := reg.getBlock(x, y+1, z)
	if above != StateNetherrack && above != StateNetherWartBlock {
		return false
	}
	reg.setBlock(x, y, z, StateNetherWartBlock)
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for i := 0; i < 200; i++ {
		px := x + int(r.NextIntN(6)) - int(r.NextIntN(6))
		py := y + int(r.NextIntN(2)) - int(r.NextIntN(5))
		pz := z + int(r.NextIntN(6)) - int(r.NextIntN(6))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		for _, d := range dirs {
			nb := reg.getBlock(px+d[0], py+d[1], pz+d[2])
			if nb == StateNetherrack || nb == StateNetherWartBlock {
				neighbors++
				if neighbors > 1 {
					break
				}
			}
		}
		if neighbors == 1 {
			reg.setBlock(px, py, pz, StateNetherWartBlock)
		}
	}
	for i := 0; i < 100; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(2)) - int(r.NextIntN(7))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		ab := reg.getBlock(px, py+1, pz)
		if ab != StateNetherrack && ab != StateNetherWartBlock {
			continue
		}
		length := sampleUniformInt(r, 1, 8)
		if r.NextIntN(6) == 0 {
			length *= 2
		}
		if r.NextIntN(5) == 0 {
			length = 1
		}
		placeWeepingVinesColumn(reg, r, px, py, pz, length, 17, 25)
	}
	return true
}

func placeWeepingVinesColumn(reg *netherRegion, r worldgen.RandomSource, x, y, z, length, minAge, maxAge int) {
	nb := loadNetherBlocks()
	cy := y
	for i := 0; i <= length; i++ {
		if isNetherAir(reg.getBlock(x, cy, z)) {
			if i == length || !isNetherAir(reg.getBlock(x, cy-1, z)) {
				age := min(max(sampleUniformInt(r, minAge, maxAge), 0), 25)
				reg.setBlock(x, cy, z, nb.weepingVines[age])
				break
			}
			reg.setBlock(x, cy, z, nb.weepingVinesPlant)
		}
		cy--
	}
}

// PlaceTwistingVines ports TwistingVinesFeature.place.
func PlaceTwistingVines(c *Chunk, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight, maxHeight int) bool {
	return placeTwistingVinesRegion(singleChunkNetherRegion(c), x, y, z, r, spreadWidth, spreadHeight, maxHeight)
}

func placeTwistingVinesRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight, maxHeight int) bool {
	if twistingVinesInvalidLocation(reg, x, y, z) {
		return false
	}
	nb := loadNetherBlocks()
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + sampleUniformInt(r, -spreadWidth, spreadWidth)
		py := y + sampleUniformInt(r, -spreadHeight, spreadHeight)
		pz := z + sampleUniformInt(r, -spreadWidth, spreadWidth)
		var ok bool
		py, ok = findFirstAirAboveGround(reg, px, py, pz)
		if !ok || twistingVinesInvalidLocation(reg, px, py, pz) {
			continue
		}
		length := sampleUniformInt(r, 1, maxHeight)
		if r.NextIntN(6) == 0 {
			length *= 2
		}
		if r.NextIntN(5) == 0 {
			length = 1
		}
		cy := py
		for step := 1; step <= length; step++ {
			if isNetherAir(reg.getBlock(px, cy, pz)) {
				if step == length || !isNetherAir(reg.getBlock(px, cy+1, pz)) {
					age := min(max(sampleUniformInt(r, 17, 25), 0), 25)
					reg.setBlock(px, cy, pz, nb.twistingVines[age])
					break
				}
				reg.setBlock(px, cy, pz, nb.twistingVinesPlant)
			}
			cy++
		}
	}
	return true
}

func findFirstAirAboveGround(reg *netherRegion, x, y, z int) (int, bool) {
	for {
		y--
		if y < netherMinY || y >= netherHeight {
			return 0, false
		}
		if !isNetherAir(reg.getBlock(x, y, z)) {
			return y + 1, true
		}
	}
}

func twistingVinesInvalidLocation(reg *netherRegion, x, y, z int) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return true
	}
	below := reg.getBlock(x, y-1, z)
	return below != StateNetherrack && below != StateWarpedNylium && below != StateWarpedWartBlock
}

// PlaceNetherForestVegetation ports NetherForestVegetationFeature.place.
func PlaceNetherForestVegetation(c *Chunk, x, y, z int, r worldgen.RandomSource, crimson bool, spreadWidth, spreadHeight int) bool {
	return placeNetherForestVegetationRegion(singleChunkNetherRegion(c), x, y, z, r, crimson, spreadWidth, spreadHeight)
}

func placeNetherForestVegetationRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, crimson bool, spreadWidth, spreadHeight int) bool {
	below := reg.getBlock(x, y-1, z)
	if below != StateCrimsonNylium && below != StateWarpedNylium {
		return false
	}
	if y < netherMinY+1 || y+1 >= netherHeight {
		return false
	}
	nb := loadNetherBlocks()
	placed := 0
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		py := y + int(r.NextIntN(int32(spreadHeight))) - int(r.NextIntN(int32(spreadHeight)))
		pz := z + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		state := pickNetherVegetationState(r, nb, crimson)
		if isNetherAir(reg.getBlock(px, py, pz)) && py > netherMinY {
			ground := reg.getBlock(px, py-1, pz)
			if ground == StateCrimsonNylium || ground == StateWarpedNylium || ground == StateSoulSoil || ground == StateNetherrack {
				reg.setBlock(px, py, pz, state)
				placed++
			}
		}
	}
	return placed > 0
}

func pickNetherVegetationState(r worldgen.RandomSource, nb *netherBlockIDs, crimson bool) uint16 {
	if crimson {
		// crimson_forest_vegetation.json: crimson_roots (87), crimson_fungus (11), warped_fungus (1) -> total 99.
		roll := int(r.NextIntN(99))
		switch {
		case roll < 87:
			return nb.crimsonRoots
		case roll < 98:
			return nb.crimsonFungus
		default:
			return nb.warpedFungus
		}
	}
	// warped_forest_vegetation.json: warped_roots (85), crimson_roots (1), warped_fungus (13), crimson_fungus (1) -> total 100.
	roll := int(r.NextIntN(100))
	switch {
	case roll < 85:
		return nb.warpedRoots
	case roll < 86:
		return nb.crimsonRoots
	case roll < 99:
		return nb.warpedFungus
	default:
		return nb.crimsonFungus
	}
}

// PlaceNetherSprouts ports NetherForestVegetationFeature for minecraft:nether_sprouts
// (spread_width=8, spread_height=4, simple_state_provider(nether_sprouts)).
func PlaceNetherSprouts(c *Chunk, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight int) bool {
	return placeNetherSproutsRegion(singleChunkNetherRegion(c), x, y, z, r, spreadWidth, spreadHeight)
}

func placeNetherSproutsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight int) bool {
	below := reg.getBlock(x, y-1, z)
	if below != StateCrimsonNylium && below != StateWarpedNylium {
		return false
	}
	if y < netherMinY+1 || y+1 >= netherHeight {
		return false
	}
	nb := loadNetherBlocks()
	placed := 0
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		py := y + int(r.NextIntN(int32(spreadHeight))) - int(r.NextIntN(int32(spreadHeight)))
		pz := z + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		if isNetherAir(reg.getBlock(px, py, pz)) && py > netherMinY {
			ground := reg.getBlock(px, py-1, pz)
			if ground == StateCrimsonNylium || ground == StateWarpedNylium || ground == StateSoulSoil || ground == StateNetherrack {
				reg.setBlock(px, py, pz, nb.netherSprouts)
				placed++
			}
		}
	}
	return placed > 0
}

// PlaceHugeFungus ports HugeFungusFeature.place.
func PlaceHugeFungus(c *Chunk, x, y, z int, r worldgen.RandomSource, crimson bool) bool {
	return placeHugeFungusRegion(singleChunkNetherRegion(c), x, y, z, r, crimson)
}

func placeHugeFungusRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, crimson bool) bool {
	validBase := StateWarpedNylium
	if crimson {
		validBase = StateCrimsonNylium
	}
	if reg.getBlock(x, y-1, z) != validBase {
		return false
	}
	height := sampleUniformInt(r, 4, 13)
	if r.NextIntN(12) == 0 {
		height *= 2
	}
	if y+height+1 >= netherHeight {
		return false
	}
	huge := r.NextFloat() < 0.06
	reg.setBlock(x, y, z, StateAir)

	nb := loadNetherBlocks()
	stemState := nb.warpedStem
	hatState := StateWarpedWartBlock
	if crimson {
		stemState = nb.crimsonStem
		hatState = StateNetherWartBlock
	}

	// placeStem
	stemRadius := 0
	if huge {
		stemRadius = 1
	}
	for dx := -stemRadius; dx <= stemRadius; dx++ {
		for dz := -stemRadius; dz <= stemRadius; dz++ {
			corner := huge && abs(dx) == stemRadius && abs(dz) == stemRadius
			for dy := 0; dy < height; dy++ {
				px, py, pz := x+dx, y+dy, z+dz
				if isNetherAir(reg.getBlock(px, py, pz)) {
					if corner {
						if r.NextFloat() < 0.1 {
							reg.setBlock(px, py, pz, stemState)
						}
					} else {
						reg.setBlock(px, py, pz, stemState)
					}
				}
			}
		}
	}

	// placeHat
	hatHeight := min(int(r.NextIntN(int32(1+height/3)))+5, height)
	startY := height - hatHeight
	for dy := startY; dy <= height; dy++ {
		radius := 1
		if dy < height-int(r.NextIntN(3)) {
			radius = 2
		}
		if hatHeight > 8 && dy < startY+4 {
			radius = 3
		}
		if huge {
			radius++
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				edgeX := dx == -radius || dx == radius
				edgeZ := dz == -radius || dz == radius
				inner := !edgeX && !edgeZ && dy != height
				corner := edgeX && edgeZ
				lower := dy < startY+3
				px, py, pz := x+dx, y+dy, z+dz
				if !isNetherAir(reg.getBlock(px, py, pz)) {
					continue
				}
				if lower {
					if !inner {
						placeFungusHatDropBlock(reg, r, px, py, pz, hatState, crimson)
					}
				} else if inner {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.1
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.1, 0.2, vineChance)
				} else if corner {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.083
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.01, 0.7, vineChance)
				} else {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.07
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.0005, 0.98, vineChance)
				}
			}
		}
	}
	return true
}

func placeFungusHatBlock(reg *netherRegion, r worldgen.RandomSource, x, y, z int, hatState, decorState uint16, decorChance, hatChance, vineChance float32) {
	if r.NextFloat() < decorChance {
		reg.setBlock(x, y, z, decorState)
	} else if r.NextFloat() < hatChance {
		reg.setBlock(x, y, z, hatState)
		if r.NextFloat() < vineChance {
			tryPlaceFungusWeepingVines(reg, r, x, y, z)
		}
	}
}

func placeFungusHatDropBlock(reg *netherRegion, r worldgen.RandomSource, x, y, z int, hatState uint16, crimson bool) {
	if reg.getBlock(x, y-1, z) == hatState {
		reg.setBlock(x, y, z, hatState)
	} else if float64(r.NextFloat()) < 0.15 {
		reg.setBlock(x, y, z, hatState)
		if crimson && r.NextIntN(11) == 0 {
			tryPlaceFungusWeepingVines(reg, r, x, y, z)
		}
	}
}

func tryPlaceFungusWeepingVines(reg *netherRegion, r worldgen.RandomSource, x, y, z int) {
	if !isNetherAir(reg.getBlock(x, y-1, z)) {
		return
	}
	length := sampleUniformInt(r, 1, 5)
	if r.NextIntN(7) == 0 {
		length *= 2
	}
	placeWeepingVinesColumn(reg, r, x, y-1, z, length, 23, 25)
}
