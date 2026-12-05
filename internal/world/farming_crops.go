// Crop growth mechanics (standard crops, beetroots, torchflower, pitcher,
// melon/pumpkin stems, nether wart, cocoa, sweet berries), columnar plants
// (sugar cane, cactus, bamboo, kelp), seed planting, crop drops, farmer
// villager AI helpers, and pumpkin carving.

package world

import (
	"math/rand"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Crops (wheat, carrots, potatoes, beetroots, melon/pumpkin stems,
//    nether wart, cocoa, sweet berries)
// ---------------------------------------------------------------------------

func cropNameToRTKind(cropName string) uint8 {
	switch cropName {
	case "minecraft:wheat":
		return rtWheat
	case "minecraft:carrots":
		return rtCarrots
	case "minecraft:potatoes":
		return rtPotatoes
	case "minecraft:beetroots":
		return rtBeetroots
	case "minecraft:melon_stem":
		return rtMelonStem
	case "minecraft:pumpkin_stem":
		return rtPumpkinStem
	case "minecraft:torchflower_crop":
		return rtTorchflowerCrop
	case "minecraft:pitcher_crop":
		return rtPitcherCrop
	default:
		return rtNone
	}
}

// CropGrowthSpeed computes vanilla CropBlock.getGrowthSpeed(block, level, pos)
// using exact float32 arithmetic from 26.1.2.jar:
//   - Base speed is 1.0f.
//   - Each `#minecraft:grows_crops` (`minecraft:farmland`) cell in the 3x3 area at y-1 adds:
//   - Underneath (dx=0, dz=0): +1.0f if dry (moisture == 0), +3.0f if hydrated (moisture > 0)
//   - Surrounding 8 cells: +0.25f if dry, +0.75f if hydrated (`pts / 4.0f`)
//   - If the same crop block is present on both a west/east neighbor and a
//     north/south neighbor, OR on any of the 4 diagonal neighbors at y, the
//     total speed is halved (`speed / 2.0f`).
func (c *Cache) CropGrowthSpeed(x, y, z int, cropName string) float64 {
	ensureFarmingTables()
	if kind := cropNameToRTKind(cropName); kind != rtNone {
		return float64(c.cropGrowthSpeedFast(nil, x, y, z, kind))
	}
	speed := float32(1.0)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			soil := c.GetBlock(x+dx, y-1, z+dz)
			pts := float32(0.0)
			if int(soil) < totalBlockStates && farmingRTDispatch[soil]&rtKindMask == rtFarmland {
				pts = 1.0
				if farmingVal[soil] > 0 {
					pts = 3.0
				}
			}
			if dx != 0 || dz != 0 {
				pts /= 4.0
			}
			speed += pts
		}
	}

	north := isBlockNamed(c.GetBlock(x, y, z-1), cropName)
	south := isBlockNamed(c.GetBlock(x, y, z+1), cropName)
	west := isBlockNamed(c.GetBlock(x-1, y, z), cropName)
	east := isBlockNamed(c.GetBlock(x+1, y, z), cropName)

	horizBoth := (west || east) && (north || south)
	diagonal := isBlockNamed(c.GetBlock(x-1, y, z-1), cropName) ||
		isBlockNamed(c.GetBlock(x+1, y, z-1), cropName) ||
		isBlockNamed(c.GetBlock(x-1, y, z+1), cropName) ||
		isBlockNamed(c.GetBlock(x+1, y, z+1), cropName)

	if horizBoth || diagonal {
		speed /= 2.0
	}
	return float64(speed)
}

func (c *Cache) cropGrowthSpeedFast(ch *Chunk, x, y, z int, cropKind uint8) float32 {
	minY, maxY := c.yBounds()
	lx, lz := x&15, z&15

	// Common interior fast path (76.6% of coordinates): all 17 sampled blocks
	// lie in a single chunk, acquired once under ch.mu.RLock().
	if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
		cx, cz := int32(x>>4), int32(z>>4)
		if ch == nil || ch.X != cx || ch.Z != cz {
			ch = c.farmingChunkAt(cx, cz)
			if ch == nil {
				return 1.0
			}
		}
		ch.mu.RLock()
		var soilSec, cropSec *[sectionVol]uint16
		soilY := y - 1
		if soilY >= minY && soilY < maxY {
			si := (soilY - MinY) >> 4
			if ch.inSectionBounds(si) {
				soilSec = ch.sections[si]
			}
		}
		if y >= minY && y < maxY {
			si := (y - MinY) >> 4
			if ch.inSectionBounds(si) {
				cropSec = ch.sections[si]
			}
		}
		speed := float32(1.0)
		if soilSec != nil {
			yOff := (soilY & 15) << 8
			for dx := -1; dx <= 1; dx++ {
				sx := lx + dx
				for dz := -1; dz <= 1; dz++ {
					soil := soilSec[yOff|((lz+dz)<<4)|sx]
					if int(soil) < totalBlockStates && farmingRTDispatch[soil]&rtKindMask == rtFarmland {
						pts := float32(1.0)
						if farmingVal[soil] > 0 {
							pts = 3.0
						}
						if dx != 0 || dz != 0 {
							pts /= 4.0
						}
						speed += pts
					}
				}
			}
		}
		if cropSec != nil {
			yOff := (y & 15) << 8
			nSt := cropSec[yOff|((lz-1)<<4)|lx]
			sSt := cropSec[yOff|((lz+1)<<4)|lx]
			wSt := cropSec[yOff|(lz<<4)|(lx-1)]
			eSt := cropSec[yOff|(lz<<4)|(lx+1)]
			north := nSt != StateAir && int(nSt) < totalBlockStates && farmingRTDispatch[nSt]&rtKindMask == cropKind
			south := sSt != StateAir && int(sSt) < totalBlockStates && farmingRTDispatch[sSt]&rtKindMask == cropKind
			west := wSt != StateAir && int(wSt) < totalBlockStates && farmingRTDispatch[wSt]&rtKindMask == cropKind
			east := eSt != StateAir && int(eSt) < totalBlockStates && farmingRTDispatch[eSt]&rtKindMask == cropKind
			if (west || east) && (north || south) {
				speed /= 2.0
			} else {
				nw := cropSec[yOff|((lz-1)<<4)|(lx-1)]
				ne := cropSec[yOff|((lz-1)<<4)|(lx+1)]
				sw := cropSec[yOff|((lz+1)<<4)|(lx-1)]
				se := cropSec[yOff|((lz+1)<<4)|(lx+1)]
				if (nw != StateAir && int(nw) < totalBlockStates && farmingRTDispatch[nw]&rtKindMask == cropKind) ||
					(ne != StateAir && int(ne) < totalBlockStates && farmingRTDispatch[ne]&rtKindMask == cropKind) ||
					(sw != StateAir && int(sw) < totalBlockStates && farmingRTDispatch[sw]&rtKindMask == cropKind) ||
					(se != StateAir && int(se) < totalBlockStates && farmingRTDispatch[se]&rtKindMask == cropKind) {
					speed /= 2.0
				}
			}
		}
		ch.mu.RUnlock()
		return speed
	}

	// Chunk-border path: batch reads per chunk into stack-allocated 3x3 grids.
	var soilGrid [3][3]uint16
	var cropGrid [3][3]uint16
	soilY := y - 1
	soilInBounds := soilY >= minY && soilY < maxY
	cropInBounds := y >= minY && y < maxY
	minX, maxX := x-1, x+1
	minZ, maxZ := z-1, z+1
	cx0, cx1 := int32(minX>>4), int32(maxX>>4)
	cz0, cz1 := int32(minZ>>4), int32(maxZ>>4)

	for cx := cx0; cx <= cx1; cx++ {
		baseX := int(cx) * 16
		for cz := cz0; cz <= cz1; cz++ {
			baseZ := int(cz) * 16
			curCh := ch
			if curCh == nil || curCh.X != cx || curCh.Z != cz {
				curCh = c.farmingChunkAt(cx, cz)
				if curCh == nil {
					continue
				}
			}
			curCh.mu.RLock()
			var soilSec, cropSec *[sectionVol]uint16
			if soilInBounds {
				si := (soilY - MinY) >> 4
				if curCh.inSectionBounds(si) {
					soilSec = curCh.sections[si]
				}
			}
			if cropInBounds {
				si := (y - MinY) >> 4
				if curCh.inSectionBounds(si) {
					cropSec = curCh.sections[si]
				}
			}
			if soilSec != nil || cropSec != nil {
				soilYOff := (soilY & 15) << 8
				cropYOff := (y & 15) << 8
				for dx := -1; dx <= 1; dx++ {
					wx := x + dx
					if int32(wx>>4) != cx {
						continue
					}
					clx := wx - baseX
					for dz := -1; dz <= 1; dz++ {
						wz := z + dz
						if int32(wz>>4) != cz {
							continue
						}
						clz := wz - baseZ
						if soilSec != nil {
							soilGrid[dx+1][dz+1] = soilSec[soilYOff|(clz<<4)|clx]
						}
						if cropSec != nil {
							cropGrid[dx+1][dz+1] = cropSec[cropYOff|(clz<<4)|clx]
						}
					}
				}
			}
			curCh.mu.RUnlock()
		}
	}

	speed := float32(1.0)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			soil := soilGrid[dx+1][dz+1]
			if int(soil) < totalBlockStates && farmingRTDispatch[soil]&rtKindMask == rtFarmland {
				pts := float32(1.0)
				if farmingVal[soil] > 0 {
					pts = 3.0
				}
				if dx != 0 || dz != 0 {
					pts /= 4.0
				}
				speed += pts
			}
		}
	}
	isSame := func(st uint16) bool {
		return st != StateAir && int(st) < totalBlockStates && farmingRTDispatch[st]&rtKindMask == cropKind
	}
	north := isSame(cropGrid[1][0])
	south := isSame(cropGrid[1][2])
	west := isSame(cropGrid[0][1])
	east := isSame(cropGrid[2][1])
	if ((west || east) && (north || south)) ||
		isSame(cropGrid[0][0]) || isSame(cropGrid[2][0]) ||
		isSame(cropGrid[0][2]) || isSame(cropGrid[2][2]) {
		speed /= 2.0
	}
	return speed
}

func cropGrowthRandomBound(speed float32) int {
	bound := int(float32(25.0)/speed) + 1
	if bound < 1 {
		return 1
	}
	return bound
}

// cropBrightnessAndSpeed reads raw brightness at (x, y, z) and (if >= minBright)
// computes CropGrowthSpeed under a single ch.mu.RLock() for interior chunk blocks.
func (c *Cache) cropBrightnessAndSpeed(ch *Chunk, x, y, z int, cropKind uint8, minBright int) (speed float32, lit bool) {
	minY, maxY := c.yBounds()
	lx, lz := x&15, z&15
	if ch != nil && lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 && y >= minY && y < maxY {
		ch.mu.RLock()
		if ch.lightReady {
			sky := ch.getLight(false, lx, y, lz)
			blk := ch.getLight(true, lx, y, lz)
			if int(sky) < minBright && int(blk) < minBright {
				ch.mu.RUnlock()
				return 0, false
			}
			var soilSec, cropSec *[sectionVol]uint16
			soilY := y - 1
			if soilY >= minY {
				si := (soilY - MinY) >> 4
				if ch.inSectionBounds(si) {
					soilSec = ch.sections[si]
				}
			}
			si := (y - MinY) >> 4
			if ch.inSectionBounds(si) {
				cropSec = ch.sections[si]
			}
			sp := float32(1.0)
			if soilSec != nil {
				yOff := (soilY & 15) << 8
				for dx := -1; dx <= 1; dx++ {
					sx := lx + dx
					for dz := -1; dz <= 1; dz++ {
						soil := soilSec[yOff|((lz+dz)<<4)|sx]
						if farmingRTDispatch[soil]&rtKindMask == rtFarmland {
							pts := float32(1.0)
							if farmingVal[soil] > 0 {
								pts = 3.0
							}
							if dx != 0 || dz != 0 {
								pts /= 4.0
							}
							sp += pts
						}
					}
				}
			}
			if cropSec != nil {
				yOff := (y & 15) << 8
				north := farmingRTDispatch[cropSec[yOff|((lz-1)<<4)|lx]]&rtKindMask == cropKind
				south := farmingRTDispatch[cropSec[yOff|((lz+1)<<4)|lx]]&rtKindMask == cropKind
				west := farmingRTDispatch[cropSec[yOff|(lz<<4)|(lx-1)]]&rtKindMask == cropKind
				east := farmingRTDispatch[cropSec[yOff|(lz<<4)|(lx+1)]]&rtKindMask == cropKind
				if ((west || east) && (north || south)) ||
					farmingRTDispatch[cropSec[yOff|((lz-1)<<4)|(lx-1)]]&rtKindMask == cropKind ||
					farmingRTDispatch[cropSec[yOff|((lz-1)<<4)|(lx+1)]]&rtKindMask == cropKind ||
					farmingRTDispatch[cropSec[yOff|((lz+1)<<4)|(lx-1)]]&rtKindMask == cropKind ||
					farmingRTDispatch[cropSec[yOff|((lz+1)<<4)|(lx+1)]]&rtKindMask == cropKind {
					sp /= 2.0
				}
			}
			ch.mu.RUnlock()
			return sp, true
		}
		ch.mu.RUnlock()
	}
	if c.rawBrightnessAtWithChunk(ch, x, y, z) < minBright {
		return 0, false
	}
	return c.cropGrowthSpeedFast(ch, x, y, z, cropKind), true
}

func (c *Cache) randomTickStandardCropWithChunk(ch *Chunk, x, y, z int, state uint16, rtKind uint8, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingVal[state] >= 7 {
		return
	}
	speed, lit := c.cropBrightnessAndSpeed(ch, x, y, z, rtKind, 9)
	if !lit {
		return
	}
	if rng.Intn(cropGrowthRandomBound(speed)) == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickBeetrootWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	// Vanilla 26.1.2 BeetrootBlock.randomTick:
	// `if (random.nextInt(3) != 0) super.randomTick(state, level, pos, random);`
	if rng.Intn(3) == 0 {
		return
	}
	if farmingVal[state] >= 3 {
		return
	}
	speed, lit := c.cropBrightnessAndSpeed(ch, x, y, z, rtBeetroots, 9)
	if !lit {
		return
	}
	if rng.Intn(cropGrowthRandomBound(speed)) == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickTorchflowerCropWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	// Vanilla 26.1.2 TorchflowerCropBlock.randomTick:
	// `if (random.nextInt(3) != 0) super.randomTick(state, level, pos, random);`
	if rng.Intn(3) == 0 {
		return
	}
	if farmingVal[state] >= 2 {
		return
	}
	speed, lit := c.cropBrightnessAndSpeed(ch, x, y, z, rtTorchflowerCrop, 9)
	if !lit {
		return
	}
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	if nextState := farmingNextState[state]; nextState != 0 {
		c.setBlockRecorded(x, y, z, nextState, res)
	}
}

func (c *Cache) advanceTorchflowerCropAt(x, y, z int, state uint16, res *BlockUpdateResult) bool {
	ensureFarmingTables()
	if int(state) < totalBlockStates {
		if nextState := farmingNextState[state]; nextState != 0 {
			return c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
	return false
}

func (c *Cache) randomTickPitcherCropWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingFlags[state]&ffPitcherLower == 0 {
		return
	}
	// Vanilla 26.1.2 PitcherCropBlock.randomTick rolls growth chance first, then calls grow -> canGrow.
	speed := c.cropGrowthSpeedFast(ch, x, y, z, rtPitcherCrop)
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	age := int(farmingVal[state])
	if age >= 4 {
		return
	}
	if c.rawBrightnessAtWithChunk(ch, x, y, z) < 8 {
		return
	}
	c.advancePitcherCropAt(x, y, z, age+1, res)
}

func (c *Cache) advancePitcherCropAt(x, lowerY, z int, targetAge int, res *BlockUpdateResult) bool {
	minY, maxY := c.yBounds()
	if lowerY <= minY || lowerY >= maxY || lowerY+1 >= maxY {
		return false
	}
	ensureFarmingTables()
	below := c.GetBlock(x, lowerY-1, z)
	if int(below) >= totalBlockStates || farmingRTDispatch[below]&rtKindMask != rtFarmland {
		return false
	}
	if targetAge < 0 {
		targetAge = 0
	}
	if targetAge > 4 {
		targetAge = 4
	}
	lowerState := statePitcherLower[targetAge]
	if lowerState == 0 {
		return false
	}
	// Vanilla 26.1.2 PitcherCropBlock.DOUBLE_PLANT_AGE_INTERSECTION = 3 (isDouble(age) => age >= 3).
	if targetAge < 3 {
		return c.setBlockRecorded(x, lowerY, z, lowerState, res)
	}
	above := c.GetBlock(x, lowerY+1, z)
	if !isAirState(above) && (int(above) >= totalBlockStates || farmingRTDispatch[above]&rtKindMask != rtPitcherCrop) {
		return false
	}
	upperState := statePitcherUpper[targetAge]
	if upperState == 0 {
		return false
	}
	c1 := c.setBlockRecorded(x, lowerY, z, lowerState, res)
	c2 := c.setBlockRecorded(x, lowerY+1, z, upperState, res)
	return c1 || c2
}

var stemDirections = [4]struct {
	facing string
	dx, dz int
}{
	{facing: "north", dx: 0, dz: -1},
	{facing: "south", dx: 0, dz: 1},
	{facing: "west", dx: -1, dz: 0},
	{facing: "east", dx: 1, dz: 0},
}

func isValidStemFruitFloor(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffValidStemFruitFloor != 0
}

func (c *Cache) randomTickStemWithChunk(ch *Chunk, x, y, z int, state uint16, rtKind uint8, rng *rand.Rand, res *BlockUpdateResult) {
	age := farmingVal[state]
	speed, lit := c.cropBrightnessAndSpeed(ch, x, y, z, rtKind, 9)
	if !lit {
		return
	}
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	if age < 7 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
		return
	}

	// Mature stem (age == 7): attempt to spawn melon / pumpkin on a random
	// horizontal neighbor cell with air and valid `#minecraft:supports_stem_fruit` soil underneath.
	dirIdx := rng.Intn(len(stemDirections))
	dir := stemDirections[dirIdx]
	nx, nz := x+dir.dx, z+dir.dz
	if !isAirState(c.GetBlock(nx, y, nz)) || !isValidStemFruitFloor(c.GetBlock(nx, y-1, nz)) {
		return
	}

	fruitState := statePumpkin
	attachedState := stateAttachedPumpkinStem[dirIdx]
	if rtKind == rtMelonStem {
		fruitState = stateMelon
		attachedState = stateAttachedMelonStem[dirIdx]
	}
	if fruitState == 0 || attachedState == 0 {
		return
	}
	if c.setBlockRecorded(nx, y, nz, fruitState, res) {
		c.setBlockRecorded(x, y, z, attachedState, res)
		c.runNeighborSupportPass(nx, y, nz, res)
		c.scheduleAround(nx, y, nz)
	}
}

func (c *Cache) randomTickNetherWartWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingVal[state] >= 3 {
		return
	}
	var below uint16
	if y-1 >= c.minY() {
		if ch != nil && ch.X == int32(x>>4) && ch.Z == int32(z>>4) {
			below = ch.GetBlock(x&15, y-1, z&15)
		} else {
			below = c.GetBlock(x, y-1, z)
		}
	}
	if int(below) >= totalBlockStates || farmingFlags[below]&ffIsSoulSand == 0 {
		return
	}
	if rng.Intn(10) == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickCocoaWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingVal[state] >= 2 {
		return
	}
	dirIdx := farmingAux[state]
	if dirIdx >= 4 {
		return
	}
	dir := stemDirections[dirIdx]
	if !c.canCocoaSurviveAtOffset(ch, x, y, z, dir.dx, dir.dz) {
		return
	}
	if rng.Intn(5) == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func isJungleLogBlock(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffIsJungleLog != 0
}

func (c *Cache) canCocoaSurviveAtOffset(ch *Chunk, x, y, z, dx, dz int) bool {
	// Vanilla CocoaBlock faces TOWARD the supporting jungle log (pos.relative(facing)).
	// We also accept the opposite side if someone placed cocoa with wall-torch facing convention.
	readAt := func(wx, wz int) uint16 {
		if ch != nil && ch.X == int32(wx>>4) && ch.Z == int32(wz>>4) {
			return ch.GetBlock(wx&15, y, wz&15)
		}
		return c.GetBlock(wx, y, wz)
	}
	st1 := readAt(x+dx, z+dz)
	if int(st1) < totalBlockStates && farmingFlags[st1]&ffIsJungleLog != 0 {
		return true
	}
	st2 := readAt(x-dx, z-dz)
	return int(st2) < totalBlockStates && farmingFlags[st2]&ffIsJungleLog != 0
}

func (c *Cache) canCocoaSurviveAt(x, y, z int, facing string) bool {
	dx, dz := facingOffset(facing)
	if dx == 0 && dz == 0 {
		return false
	}
	ensureFarmingTables()
	return c.canCocoaSurviveAtOffset(nil, x, y, z, dx, dz)
}

func facingOffset(facing string) (dx, dz int) {
	switch facing {
	case "north":
		return 0, -1
	case "south":
		return 0, 1
	case "west":
		return -1, 0
	case "east":
		return 1, 0
	default:
		return 0, 0
	}
}

func (c *Cache) randomTickSweetBerryBushWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingVal[state] >= 3 {
		return
	}
	if c.rawBrightnessAtWithChunk(ch, x, y+1, z) < 9 {
		return
	}
	if rng.Intn(5) == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

// HarvestSweetBerryBush harvests a sweet_berry_bush at (x, y, z) on right-click:
//   - age 2 drops 1..2 sweet_berries and resets age to 1
//   - age 3 drops 2..3 sweet_berries and resets age to 1
//   - age 0..1 drops 0 berries and leaves the bush unchanged.
func (c *Cache) HarvestSweetBerryBush(x, y, z int, rng *rand.Rand) (berries int, res BlockUpdateResult) {
	ensureFarmingTables()
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates || farmingRTDispatch[state]&rtKindMask != rtSweetBerryBush {
		return 0, res
	}
	age := farmingVal[state]
	if age < 2 {
		return 0, res
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	berries = 1 + rng.Intn(2)
	if age == 3 {
		berries++
	}
	if stateSweetBerryAge1 != 0 {
		c.setBlockRecorded(x, y, z, stateSweetBerryAge1, &res)
	}
	return berries, res
}

// ---------------------------------------------------------------------------
// Sugar Cane, Cactus, Bamboo & Kelp Growth
// ---------------------------------------------------------------------------

func (c *Cache) randomTickSugarCaneWithChunk(ch *Chunk, x, y, z int, state uint16, res *BlockUpdateResult) {
	minY, maxY := c.yBounds()
	if y+1 >= maxY {
		return
	}
	cx, cz := int32(x>>4), int32(z>>4)
	if ch == nil || ch.X != cx || ch.Z != cz {
		ch = c.farmingChunkAt(cx, cz)
		if ch == nil {
			return
		}
	}
	lx, lz := x&15, z&15
	ch.mu.RLock()
	above := ch.getBlock(lx, y+1, lz)
	if !isAirState(above) {
		ch.mu.RUnlock()
		return
	}
	height := 1
	for height < 3 && y-height >= minY {
		st := ch.getBlock(lx, y-height, lz)
		if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtSugarCane {
			break
		}
		height++
	}
	ch.mu.RUnlock()

	if height >= 3 {
		return
	}
	if farmingVal[state] >= 15 {
		if stateSugarCaneAge0 == 0 {
			return
		}
		c.setBlockRecorded(x, y+1, z, stateSugarCaneAge0, res)
		c.setBlockRecorded(x, y, z, stateSugarCaneAge0, res)
	} else if nextState := farmingNextState[state]; nextState != 0 {
		c.setBlockRecorded(x, y, z, nextState, res)
	}
}

// CactusMaxHeight is the maximum natural growth height of a cactus column (3 blocks).
const CactusMaxHeight = 3

// CactusAttemptFlowerAge is the cactus age (8) at which a random tick attempts
// to grow a `minecraft:cactus_flower` above the cactus in vanilla 26.1.2
// (`CactusBlock.ATTEMPT_GROW_CACTUS_FLOWER_AGE`).
const CactusAttemptFlowerAge = 8

// CactusFlowerSmallChance (10%) and CactusFlowerTallChance (25%) are the
// probabilities of growing a `minecraft:cactus_flower` when a cactus reaches
// age 8 at height < 3 vs height >= 3 in vanilla 26.1.2.
const (
	CactusFlowerSmallChance = 0.10
	CactusFlowerTallChance  = 0.25
)

func (c *Cache) randomTickCactusWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	minY, maxY := c.yBounds()
	if y+1 >= maxY {
		return
	}
	cx, cz := int32(x>>4), int32(z>>4)
	if ch == nil || ch.X != cx || ch.Z != cz {
		ch = c.farmingChunkAt(cx, cz)
		if ch == nil {
			return
		}
	}
	lx, lz := x&15, z&15
	ch.mu.RLock()
	above := ch.getBlock(lx, y+1, lz)
	if !isAirState(above) {
		ch.mu.RUnlock()
		return
	}
	height := 1
	for height < CactusMaxHeight && y-height >= minY {
		st := ch.getBlock(lx, y-height, lz)
		if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtCactus {
			break
		}
		height++
	}
	ch.mu.RUnlock()

	age := int(farmingVal[state])
	if height >= CactusMaxHeight && age >= 15 {
		return
	}
	if age == CactusAttemptFlowerAge && c.canCactusSurviveAt(x, y+1, z) {
		chance := CactusFlowerSmallChance
		if height >= CactusMaxHeight {
			chance = CactusFlowerTallChance
		}
		if rng.Float64() <= chance && stateCactusFlower != 0 {
			c.setBlockRecorded(x, y+1, z, stateCactusFlower, res)
		}
	} else if age >= 15 && height < CactusMaxHeight {
		if stateCactusAge0 == 0 {
			return
		}
		c.setBlockRecorded(x, y+1, z, stateCactusAge0, res)
		c.setBlockRecorded(x, y, z, stateCactusAge0, res)
		c.runNeighborSupportPass(x, y+1, z, res)
		return
	}
	if age < 15 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickBambooWithChunk(ch *Chunk, x, y, z int, state uint16, rtKind uint8, rng *rand.Rand, res *BlockUpdateResult) {
	minY, maxY := c.yBounds()
	if y+1 >= maxY {
		return
	}
	cx, cz := int32(x>>4), int32(z>>4)
	if ch == nil || ch.X != cx || ch.Z != cz {
		ch = c.farmingChunkAt(cx, cz)
		if ch == nil {
			return
		}
	}
	lx, lz := x&15, z&15
	ch.mu.RLock()
	above := ch.getBlock(lx, y+1, lz)
	if !isAirState(above) {
		ch.mu.RUnlock()
		return
	}
	lightReady := ch.lightReady
	bright := 0
	if lightReady {
		sky := ch.getLight(false, lx, y+1, lz)
		blk := ch.getLight(true, lx, y+1, lz)
		if sky > blk {
			bright = int(sky)
		} else {
			bright = int(blk)
		}
	}
	ch.mu.RUnlock()

	if !lightReady {
		bright = c.rawBrightnessAtWithChunk(ch, x, y+1, z)
	}
	if bright < 9 || rng.Intn(3) != 0 {
		return
	}
	if rtKind == rtBambooSapling {
		if stateBambooBase != 0 && stateBambooSmall0 != 0 {
			c.setBlockRecorded(x, y, z, stateBambooBase, res)
			c.setBlockRecorded(x, y+1, z, stateBambooSmall0, res)
		}
		return
	}
	if farmingVal[state] != 0 {
		return
	}
	ch.mu.RLock()
	height := 1
	for y-height >= minY {
		st := ch.getBlock(lx, y-height, lz)
		if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtBamboo {
			break
		}
		height++
		if height >= 16 {
			ch.mu.RUnlock()
			return
		}
	}
	ch.mu.RUnlock()
	c.growBambooOneStep(x, y, z, height, rng, res)
}

func (c *Cache) growBambooOneStep(x, y, z, height int, rng *rand.Rand, res *BlockUpdateResult) bool {
	if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
		return false
	}
	ensureFarmingTables()
	ageIdx := 0
	if height >= 3 {
		ageIdx = 1
	}
	stageIdx := 0
	if height >= 11 && rng.Intn(2) == 0 || height >= 15 {
		stageIdx = 1
	}
	leavesIdx := 1 // "small"
	if height >= 4 {
		leavesIdx = 2 // "large"
	}
	topState := stateBambooTop[ageIdx][leavesIdx][stageIdx]
	if topState == 0 {
		return false
	}
	c.setBlockRecorded(x, y+1, z, topState, res)
	return true
}

func (c *Cache) growBambooWithBonemeal(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) bool {
	ensureFarmingTables()
	// Walk to the top of the bamboo column.
	topY := y
	curTop := c.GetBlock(x, topY, z)
	if int(curTop) < totalBlockStates && farmingRTDispatch[curTop]&rtKindMask == rtBambooSapling {
		if topY+1 >= c.maxY() || !isAirState(c.GetBlock(x, topY+1, z)) {
			return false
		}
		if stateBambooBase != 0 && stateBambooSmall0 != 0 {
			c.setBlockRecorded(x, topY, z, stateBambooBase, res)
			c.setBlockRecorded(x, topY+1, z, stateBambooSmall0, res)
			return true
		}
		return false
	}
	minY, maxY := c.yBounds()
	for topY+1 < maxY {
		st := c.GetBlock(x, topY+1, z)
		if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtBamboo {
			break
		}
		topY++
	}
	height := 1
	for topY-height >= minY {
		st := c.GetBlock(x, topY-height, z)
		if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtBamboo {
			break
		}
		height++
	}
	if height >= 16 {
		return false
	}
	steps := 1 + rng.Intn(2)
	grew := false
	for i := 0; i < steps && height < 16; i++ {
		if !c.growBambooOneStep(x, topY, z, height, rng, res) {
			break
		}
		topY++
		height++
		grew = true
	}
	return grew
}

func (c *Cache) randomTickKelpWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingVal[state] >= 25 || y+1 >= c.maxY() {
		return
	}
	var above uint16
	if ch != nil && ch.X == int32(x>>4) && ch.Z == int32(z>>4) {
		above = ch.GetBlock(x&15, y+1, z&15)
	} else {
		above = c.GetBlock(x, y+1, z)
	}
	if int(above) >= totalBlockStates || farmingFlags[above]&ffIsSourceWater == 0 {
		return
	}
	if rng.Float64() < 0.14 {
		nextTip := farmingNextState[state]
		if stateKelpPlant != 0 && nextTip != 0 {
			c.setBlockRecorded(x, y, z, stateKelpPlant, res)
			c.setBlockRecorded(x, y+1, z, nextTip, res)
		}
	}
}

func (c *Cache) growKelpWithBonemeal(x, y, z int, res *BlockUpdateResult) bool {
	ensureFarmingTables()
	topY := y
	maxY := c.maxY()
	for topY+1 < maxY {
		st := c.GetBlock(x, topY+1, z)
		if int(st) >= totalBlockStates || farmingFlags[st]&ffIsKelpOrPlant == 0 {
			break
		}
		topY++
	}
	if topY+1 >= maxY || !isSourceWater(c.GetBlock(x, topY+1, z)) {
		return false
	}
	topState := c.GetBlock(x, topY, z)
	if int(topState) >= totalBlockStates {
		return false
	}
	var age uint8
	if farmingRTDispatch[topState]&rtKindMask == rtKelp {
		age = farmingVal[topState]
	}
	if age >= 25 {
		return false
	}
	tipState := stateKelpAge[age+1]
	if stateKelpPlant == 0 || tipState == 0 {
		return false
	}
	c.setBlockRecorded(x, topY, z, stateKelpPlant, res)
	c.setBlockRecorded(x, topY+1, z, tipState, res)
	return true
}

func isSourceWater(state uint16) bool {
	if state == StateWater {
		return true
	}
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffIsSourceWater != 0
}

// canCactusSurviveAt reports whether a `minecraft:cactus` block can survive at
// (x, y, z): requires `cactus`, `sand`, or `red_sand` below and no solid,
// cactus, or lava horizontal neighbors (`CactusBlock.canSurvive`).
func (c *Cache) canCactusSurviveAt(x, y, z int) bool {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return false
	}
	ensureFarmingTables()
	below := c.GetBlock(x, y-1, z)
	if int(below) >= totalBlockStates ||
		(farmingRTDispatch[below]&rtKindMask != rtCactus && farmingFlags[below]&ffIsSandOrRedSand == 0) {
		return false
	}
	for _, off := range horizontalOffsets {
		h := c.GetBlock(x+off[0], y, z+off[2])
		if isSolidState(h) ||
			(int(h) < totalBlockStates && (farmingRTDispatch[h]&rtKindMask == rtCactus || farmingFlags[h]&ffIsLava != 0)) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Planting Seeds / Crops & Harvest / Decay Drop Helpers
// ---------------------------------------------------------------------------

// PlantCropItemAt attempts to plant a seed, crop, sapling, cocoa bean, berry,
// sugar cane, bamboo, or kelp item against clicked block (x, y, z) on face
// (0=down, 1=up, 2=north, 3=south, 4=west, 5=east).
func (c *Cache) PlantCropItemAt(x, y, z int, face int, itemName string) (planted bool, plantedBlock string, res BlockUpdateResult) {
	id := strings.TrimSpace(strings.ToLower(itemName))
	if id == "" {
		return false, "", res
	}
	if !strings.Contains(id, ":") {
		id = "minecraft:" + id
	}

	// Cocoa beans attach to horizontal faces (2..5) of a jungle log.
	if id == "minecraft:cocoa_beans" || id == "minecraft:cocoa" {
		if !isJungleLogBlock(c.GetBlock(x, y, z)) {
			return false, "", res
		}
		var px, pz int
		var facing string
		switch face {
		case 2: // clicked north face -> pod at z-1 facing south toward log
			px, pz, facing = x, z-1, "south"
		case 3: // clicked south face -> pod at z+1 facing north toward log
			px, pz, facing = x, z+1, "north"
		case 4: // clicked west face -> pod at x-1 facing east toward log
			px, pz, facing = x-1, y, "east"
			pz = z
		case 5: // clicked east face -> pod at x+1 facing west toward log
			px, pz, facing = x+1, z, "west"
		default:
			return false, "", res
		}
		if !isAirState(c.GetBlock(px, y, pz)) {
			return false, "", res
		}
		cocoaState, ok := nameToStateID("minecraft:cocoa", map[string]string{"age": "0", "facing": facing})
		if !ok {
			return false, "", res
		}
		ok, res = c.ApplyBlockWithUpdates(px, y, pz, cocoaState)
		return ok, "minecraft:cocoa", res
	}

	// All floor-planted crops/seeds/saplings require clicking the top face (face == 1)
	// and placing into the cell at (x, y+1, z).
	if face != 1 {
		return false, "", res
	}
	py := y + 1
	if py < c.minY() || py >= c.maxY() {
		return false, "", res
	}

	if id == "minecraft:kelp" {
		if !isSourceWater(c.GetBlock(x, py, z)) {
			return false, "", res
		}
		below := c.GetBlock(x, y, z)
		if !isBlockNamed(below, "minecraft:kelp") && !isBlockNamed(below, "minecraft:kelp_plant") &&
			(!isSturdySupportBlock(below) || isBlockNamed(below, "minecraft:magma_block")) {
			return false, "", res
		}
		kelpState, ok := nameToStateID("minecraft:kelp", map[string]string{"age": "0"})
		if !ok {
			return false, "", res
		}
		ok, res = c.ApplyBlockWithUpdates(x, py, z, kelpState)
		return ok, "minecraft:kelp", res
	}

	if !isAirState(c.GetBlock(x, py, z)) {
		return false, "", res
	}

	var blockName string
	var props map[string]string
	switch id {
	case "minecraft:wheat_seeds", "minecraft:wheat":
		blockName = "minecraft:wheat"
		props = map[string]string{"age": "0"}
	case "minecraft:carrot", "minecraft:carrots":
		blockName = "minecraft:carrots"
		props = map[string]string{"age": "0"}
	case "minecraft:potato", "minecraft:potatoes":
		blockName = "minecraft:potatoes"
		props = map[string]string{"age": "0"}
	case "minecraft:beetroot_seeds", "minecraft:beetroots":
		blockName = "minecraft:beetroots"
		props = map[string]string{"age": "0"}
	case "minecraft:melon_seeds", "minecraft:melon_stem":
		blockName = "minecraft:melon_stem"
		props = map[string]string{"age": "0"}
	case "minecraft:pumpkin_seeds", "minecraft:pumpkin_stem":
		blockName = "minecraft:pumpkin_stem"
		props = map[string]string{"age": "0"}
	case "minecraft:torchflower_seeds", "minecraft:torchflower_crop":
		blockName = "minecraft:torchflower_crop"
		props = map[string]string{"age": "0"}
	case "minecraft:pitcher_pod", "minecraft:pitcher_crop":
		blockName = "minecraft:pitcher_crop"
		props = map[string]string{"age": "0", "half": "lower"}
	case "minecraft:nether_wart":
		blockName = "minecraft:nether_wart"
		props = map[string]string{"age": "0"}
	case "minecraft:sweet_berries", "minecraft:sweet_berry_bush":
		blockName = "minecraft:sweet_berry_bush"
		props = map[string]string{"age": "0"}
	case "minecraft:sugar_cane":
		blockName = "minecraft:sugar_cane"
		props = map[string]string{"age": "0"}
	case "minecraft:bamboo":
		if isBlockNamed(c.GetBlock(x, y, z), "minecraft:bamboo") || isBlockNamed(c.GetBlock(x, y, z), "minecraft:bamboo_sapling") {
			blockName = "minecraft:bamboo"
			props = map[string]string{"age": "0", "leaves": "small", "stage": "0"}
		} else {
			blockName = "minecraft:bamboo_sapling"
		}
	case "minecraft:azalea", "minecraft:flowering_azalea":
		blockName = id
	case "minecraft:mangrove_propagule":
		blockName = id
		props = map[string]string{"age": "0", "hanging": "false", "stage": "0", "waterlogged": "false"}
	default:
		if strings.HasSuffix(id, "_sapling") {
			blockName = id
			props = map[string]string{"stage": "0"}
		} else {
			return false, "", res
		}
	}

	targetState, ok := nameToStateID(blockName, props)
	if !ok {
		return false, "", res
	}
	if _, survives := c.evaluateBlockSurvival(x, py, z, targetState); !survives {
		return false, "", res
	}
	ok, res = c.ApplyBlockWithUpdates(x, py, z, targetState)
	return ok, blockName, res
}

// CropDropsForBlock computes the vanilla item drops when a crop, stem, berry
// bush, cocoa pod, melon, or nether wart block state is broken.
func CropDropsForBlock(state uint16, fortuneLevel int, rng *rand.Rand) []ItemStack {
	info, ok := stateByID(state)
	if !ok {
		return nil
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if fortuneLevel < 0 {
		fortuneLevel = 0
	}
	age, _ := strconv.Atoi(info.Properties["age"])

	switch info.Name {
	case "minecraft:wheat":
		if age >= 7 {
			seeds := 1 + rng.Intn(4+fortuneLevel)
			return []ItemStack{
				NewNamedItemStack("minecraft:wheat", 1),
				NewNamedItemStack("minecraft:wheat_seeds", int32(seeds)),
			}
		}
		return []ItemStack{NewNamedItemStack("minecraft:wheat_seeds", 1)}

	case "minecraft:carrots":
		if age >= 7 {
			count := 2 + rng.Intn(4+fortuneLevel)
			return []ItemStack{NewNamedItemStack("minecraft:carrot", int32(count))}
		}
		return []ItemStack{NewNamedItemStack("minecraft:carrot", 1)}

	case "minecraft:potatoes":
		if age >= 7 {
			count := 2 + rng.Intn(4+fortuneLevel)
			out := []ItemStack{NewNamedItemStack("minecraft:potato", int32(count))}
			if rng.Intn(50) == 0 {
				out = append(out, NewNamedItemStack("minecraft:poisonous_potato", 1))
			}
			return out
		}
		return []ItemStack{NewNamedItemStack("minecraft:potato", 1)}

	case "minecraft:beetroots":
		if age >= 3 {
			seeds := 1 + rng.Intn(4+fortuneLevel)
			return []ItemStack{
				NewNamedItemStack("minecraft:beetroot", 1),
				NewNamedItemStack("minecraft:beetroot_seeds", int32(seeds)),
			}
		}
		return []ItemStack{NewNamedItemStack("minecraft:beetroot_seeds", 1)}

	case "minecraft:melon_stem", "minecraft:attached_melon_stem":
		return []ItemStack{NewNamedItemStack("minecraft:melon_seeds", 1)}

	case "minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem":
		return []ItemStack{NewNamedItemStack("minecraft:pumpkin_seeds", 1)}

	case "minecraft:melon":
		slices := 3 + rng.Intn(5+fortuneLevel)
		if slices > 9 {
			slices = 9
		}
		return []ItemStack{NewNamedItemStack("minecraft:melon_slice", int32(slices))}

	case "minecraft:nether_wart":
		if age >= 3 {
			count := 2 + rng.Intn(3+fortuneLevel)
			return []ItemStack{NewNamedItemStack("minecraft:nether_wart", int32(count))}
		}
		return []ItemStack{NewNamedItemStack("minecraft:nether_wart", 1)}

	case "minecraft:cocoa":
		if age >= 2 {
			return []ItemStack{NewNamedItemStack("minecraft:cocoa_beans", 3)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:cocoa_beans", 1)}

	case "minecraft:sweet_berry_bush":
		if age == 2 {
			return []ItemStack{NewNamedItemStack("minecraft:sweet_berries", int32(1+rng.Intn(2)))}
		}
		if age >= 3 {
			return []ItemStack{NewNamedItemStack("minecraft:sweet_berries", int32(2+rng.Intn(2)))}
		}
		return nil

	case "minecraft:torchflower_crop":
		return []ItemStack{NewNamedItemStack("minecraft:torchflower_seeds", 1)}

	case "minecraft:torchflower":
		return []ItemStack{NewNamedItemStack("minecraft:torchflower", 1)}

	case "minecraft:pitcher_crop":
		if info.Properties["half"] == "upper" {
			return nil
		}
		if age >= 4 {
			return []ItemStack{NewNamedItemStack("minecraft:pitcher_plant", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:pitcher_pod", 1)}

	case "minecraft:pitcher_plant":
		if info.Properties["half"] == "upper" {
			return nil
		}
		return []ItemStack{NewNamedItemStack("minecraft:pitcher_plant", 1)}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Farmer Villager AI Helpers (HarvestFarmland & UseBonemeal)
// ---------------------------------------------------------------------------

// IsMatureFarmerCropState reports whether state is a fully mature farmer-harvestable
// crop (`wheat[age=7]`, `carrots[age=7]`, `potatoes[age=7]`, `beetroots[age=3]`).
func IsMatureFarmerCropState(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffIsMatureFarmerCrop != 0
}

// IsVillagerPlantableSeed reports whether itemName belongs to the vanilla
// `#minecraft:villager_plantable_seeds` item tag (`wheat_seeds`, `potato`,
// `carrot`, `beetroot_seeds`, `torchflower_seeds`, `pitcher_pod`).
func IsVillagerPlantableSeed(itemName string) bool {
	_, _, ok := FarmerPlantableSeedBlockState(itemName)
	return ok
}

// FarmerPlantableSeedBlockState maps a `#minecraft:villager_plantable_seeds`
// item ID to the initial crop block state placed on farmland.
func FarmerPlantableSeedBlockState(itemName string) (uint16, string, bool) {
	id := strings.TrimSpace(strings.ToLower(itemName))
	if id == "" {
		return StateAir, "", false
	}
	if !strings.Contains(id, ":") {
		id = "minecraft:" + id
	}
	var blockName string
	var props map[string]string
	switch id {
	case "minecraft:wheat_seeds":
		blockName = "minecraft:wheat"
		props = map[string]string{"age": "0"}
	case "minecraft:carrot", "minecraft:carrots":
		blockName = "minecraft:carrots"
		props = map[string]string{"age": "0"}
	case "minecraft:potato", "minecraft:potatoes":
		blockName = "minecraft:potatoes"
		props = map[string]string{"age": "0"}
	case "minecraft:beetroot_seeds":
		blockName = "minecraft:beetroots"
		props = map[string]string{"age": "0"}
	case "minecraft:torchflower_seeds":
		blockName = "minecraft:torchflower_crop"
		props = map[string]string{"age": "0"}
	case "minecraft:pitcher_pod":
		blockName = "minecraft:pitcher_crop"
		props = map[string]string{"age": "0", "half": "lower"}
	default:
		return StateAir, "", false
	}
	st, ok := nameToStateID(blockName, props)
	return st, blockName, ok
}

// CanFarmerWorkAt reports whether a Farmer villager can harvest a mature crop
// or plant a seed at crop position (x, y, z) above `minecraft:farmland` at (x, y-1, z).
func (c *Cache) CanFarmerWorkAt(x, y, z int, hasPlantableSeeds bool) (harvestable bool, plantable bool) {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return false, false
	}
	if !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:farmland") {
		return false, false
	}
	cur := c.GetBlock(x, y, z)
	if IsMatureFarmerCropState(cur) {
		return true, false
	}
	if hasPlantableSeeds && isAirState(cur) {
		return false, true
	}
	return false, false
}

// FarmerHarvestAndReplantAt executes a Farmer villager's `HarvestFarmland` action
// at crop position (x, y, z) above `minecraft:farmland` at (x, y-1, z):
//   - If (x, y, z) holds a mature crop (`IsMatureFarmerCropState`), breaks it,
//     returns its vanilla drops, and optionally replants `seedItemName` if
//     valid (`consumedSeed == true`).
//   - If (x, y, z) is air and `seedItemName` is a valid villager plantable seed,
//     plants the initial crop state and returns `consumedSeed == true`.
func (c *Cache) FarmerHarvestAndReplantAt(x, y, z int, seedItemName string, rng *rand.Rand) (drops []ItemStack, consumedSeed bool, res BlockUpdateResult, changed bool) {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return nil, false, res, false
	}
	if !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:farmland") {
		return nil, false, res, false
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	cur := c.GetBlock(x, y, z)
	if IsMatureFarmerCropState(cur) {
		drops = CropDropsForBlock(cur, 0, rng)
		c.setBlockRecorded(x, y, z, StateAir, &res)
		if plantState, _, ok := FarmerPlantableSeedBlockState(seedItemName); ok {
			c.setBlockRecorded(x, y, z, plantState, &res)
			consumedSeed = true
		}
		c.runNeighborSupportPass(x, y, z, &res)
		c.scheduleAround(x, y, z)
		return drops, consumedSeed, res, true
	}
	if isAirState(cur) {
		if plantState, _, ok := FarmerPlantableSeedBlockState(seedItemName); ok {
			if c.setBlockRecorded(x, y, z, plantState, &res) {
				c.runNeighborSupportPass(x, y, z, &res)
				c.scheduleAround(x, y, z)
				return nil, true, res, true
			}
		}
	}
	return nil, false, res, false
}

// ---------------------------------------------------------------------------
// Pumpkin Carving (`PumpkinBlock.useItemOn`)
// ---------------------------------------------------------------------------

// CarvePumpkinAt converts a `minecraft:pumpkin` at (x, y, z) into
// `minecraft:carved_pumpkin[facing=...]` and returns `4x minecraft:pumpkin_seeds`,
// matching vanilla `PumpkinBlock.useItemOn`:
//   - If `clickedFace` is a horizontal direction (`north`, `south`, `west`, `east`),
//     uses `clickedFace`.
//   - Otherwise (`up` or `down`), uses the opposite of `playerHorizontalFacing`.
func (c *Cache) CarvePumpkinAt(x, y, z int, clickedFace, playerHorizontalFacing string) (carvedState uint16, seeds ItemStack, ok bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return StateAir, ItemStack{}, false, res
	}
	if !isBlockNamed(c.GetBlock(x, y, z), "minecraft:pumpkin") {
		return StateAir, ItemStack{}, false, res
	}
	facing := strings.ToLower(strings.TrimSpace(clickedFace))
	switch facing {
	case "north", "south", "west", "east":
	default:
		switch strings.ToLower(strings.TrimSpace(playerHorizontalFacing)) {
		case "north":
			facing = "south"
		case "south":
			facing = "north"
		case "west":
			facing = "east"
		case "east":
			facing = "west"
		default:
			facing = "north"
		}
	}
	nextState, okSt := nameToStateID("minecraft:carved_pumpkin", map[string]string{"facing": facing})
	if !okSt {
		return StateAir, ItemStack{}, false, res
	}
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, nextState)
	if !applied {
		return StateAir, ItemStack{}, false, res
	}
	return nextState, NewNamedItemStack("minecraft:pumpkin_seeds", 4), true, upd
}
