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
	speed := float32(1.0)
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			soil := c.GetBlock(x+dx, y-1, z+dz)
			pts := float32(0.0)
			if sInfo, ok := stateByID(soil); ok && sInfo.Name == "minecraft:farmland" {
				pts = 1.0
				moisture, _ := strconv.Atoi(sInfo.Properties["moisture"])
				if moisture > 0 {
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

func cropGrowthRandomBound(speed float32) int {
	bound := int(float32(25.0)/speed) + 1
	if bound < 1 {
		return 1
	}
	return bound
}

func (c *Cache) randomTickStandardCrop(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if c.RawBrightnessAt(x, y, z) < 9 {
		return
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 7 {
		return
	}
	speed := float32(c.CropGrowthSpeed(x, y, z, info.Name))
	if rng.Intn(cropGrowthRandomBound(speed)) == 0 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickBeetroot(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	// Vanilla 26.1.2 BeetrootBlock.randomTick:
	// `if (random.nextInt(3) != 0) super.randomTick(state, level, pos, random);`
	if rng.Intn(3) == 0 {
		return
	}
	if c.RawBrightnessAt(x, y, z) < 9 {
		return
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 3 {
		return
	}
	speed := float32(c.CropGrowthSpeed(x, y, z, info.Name))
	if rng.Intn(cropGrowthRandomBound(speed)) == 0 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickTorchflowerCrop(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	// Vanilla 26.1.2 TorchflowerCropBlock.randomTick:
	// `if (random.nextInt(3) != 0) super.randomTick(state, level, pos, random);`
	if rng.Intn(3) == 0 {
		return
	}
	if c.RawBrightnessAt(x, y, z) < 9 {
		return
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 2 {
		return
	}
	speed := float32(c.CropGrowthSpeed(x, y, z, info.Name))
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	c.advanceTorchflowerCropAt(x, y, z, state, info, res)
}

func (c *Cache) advanceTorchflowerCropAt(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) bool {
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil {
		return false
	}
	if age <= 0 {
		if nextState, ok := withStateProperty(state, "age", "1"); ok {
			return c.setBlockRecorded(x, y, z, nextState, res)
		}
		return false
	}
	if flowerState, ok := nameToStateID("minecraft:torchflower", nil); ok {
		return c.setBlockRecorded(x, y, z, flowerState, res)
	}
	return false
}

func (c *Cache) randomTickPitcherCrop(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if info.Properties["half"] != "lower" {
		return
	}
	// Vanilla 26.1.2 PitcherCropBlock.randomTick rolls growth chance first, then calls grow -> canGrow.
	speed := float32(c.CropGrowthSpeed(x, y, z, info.Name))
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 4 {
		return
	}
	if c.RawBrightnessAt(x, y, z) < 8 {
		return
	}
	c.advancePitcherCropAt(x, y, z, age+1, res)
}

func (c *Cache) advancePitcherCropAt(x, lowerY, z int, targetAge int, res *BlockUpdateResult) bool {
	if lowerY <= c.minY() || lowerY >= c.maxY() || lowerY+1 >= c.maxY() {
		return false
	}
	if !isBlockNamed(c.GetBlock(x, lowerY-1, z), "minecraft:farmland") {
		return false
	}
	if targetAge > 4 {
		targetAge = 4
	}
	ageStr := strconv.Itoa(targetAge)
	lowerState, okLower := nameToStateID("minecraft:pitcher_crop", map[string]string{
		"age":  ageStr,
		"half": "lower",
	})
	if !okLower {
		return false
	}
	// Vanilla 26.1.2 PitcherCropBlock.DOUBLE_PLANT_AGE_INTERSECTION = 3 (isDouble(age) => age >= 3).
	if targetAge < 3 {
		return c.setBlockRecorded(x, lowerY, z, lowerState, res)
	}
	above := c.GetBlock(x, lowerY+1, z)
	if !isAirState(above) && !isBlockNamed(above, "minecraft:pitcher_crop") {
		return false
	}
	upperState, okUpper := nameToStateID("minecraft:pitcher_crop", map[string]string{
		"age":  ageStr,
		"half": "upper",
	})
	if !okUpper {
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
	if state == StateGrass || state == StateDirt || state == StateCoarseDirt ||
		state == StatePodzol || state == StateMycelium {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:farmland", "minecraft:dirt", "minecraft:coarse_dirt",
		"minecraft:rooted_dirt", "minecraft:podzol", "minecraft:mycelium",
		"minecraft:grass_block", "minecraft:moss_block", "minecraft:pale_moss_block",
		"minecraft:mud", "minecraft:muddy_mangrove_roots":
		return true
	}
	return false
}

func (c *Cache) randomTickStem(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if c.RawBrightnessAt(x, y, z) < 9 {
		return
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil {
		return
	}
	speed := float32(c.CropGrowthSpeed(x, y, z, info.Name))
	if rng.Intn(cropGrowthRandomBound(speed)) != 0 {
		return
	}
	if age < 7 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
		return
	}

	// Mature stem (age == 7): attempt to spawn melon / pumpkin on a random
	// horizontal neighbor cell with air and valid `#minecraft:supports_stem_fruit` soil underneath.
	dir := stemDirections[rng.Intn(len(stemDirections))]
	nx, nz := x+dir.dx, z+dir.dz
	if !isAirState(c.GetBlock(nx, y, nz)) || !isValidStemFruitFloor(c.GetBlock(nx, y-1, nz)) {
		return
	}

	fruitName := "minecraft:pumpkin"
	attachedName := "minecraft:attached_pumpkin_stem"
	if info.Name == "minecraft:melon_stem" {
		fruitName = "minecraft:melon"
		attachedName = "minecraft:attached_melon_stem"
	}
	fruitState, okFruit := nameToStateID(fruitName, nil)
	attachedState, okAttached := nameToStateID(attachedName, map[string]string{"facing": dir.facing})
	if !okFruit || !okAttached {
		return
	}
	if c.setBlockRecorded(nx, y, nz, fruitState, res) {
		c.setBlockRecorded(x, y, z, attachedState, res)
		c.runNeighborSupportPass(nx, y, nz, res)
		c.scheduleAround(nx, y, nz)
	}
}

func (c *Cache) randomTickNetherWart(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 3 {
		return
	}
	if !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:soul_sand") {
		return
	}
	if rng.Intn(10) == 0 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickCocoa(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 2 {
		return
	}
	if !c.canCocoaSurviveAt(x, y, z, info.Properties["facing"]) {
		return
	}
	if rng.Intn(5) == 0 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func isJungleLogBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:jungle_log", "minecraft:stripped_jungle_log",
		"minecraft:jungle_wood", "minecraft:stripped_jungle_wood":
		return true
	}
	return false
}

func (c *Cache) canCocoaSurviveAt(x, y, z int, facing string) bool {
	dx, dz := facingOffset(facing)
	if dx == 0 && dz == 0 {
		return false
	}
	// Vanilla CocoaBlock faces TOWARD the supporting jungle log (pos.relative(facing)).
	// We also accept the opposite side if someone placed cocoa with wall-torch facing convention.
	if isJungleLogBlock(c.GetBlock(x+dx, y, z+dz)) {
		return true
	}
	return isJungleLogBlock(c.GetBlock(x-dx, y, z-dz))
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

func (c *Cache) randomTickSweetBerryBush(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age >= 3 {
		return
	}
	if c.RawBrightnessAt(x, y+1, z) < 9 {
		return
	}
	if rng.Intn(5) == 0 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

// HarvestSweetBerryBush harvests a sweet_berry_bush at (x, y, z) on right-click:
//   - age 2 drops 1..2 sweet_berries and resets age to 1
//   - age 3 drops 2..3 sweet_berries and resets age to 1
//   - age 0..1 drops 0 berries and leaves the bush unchanged.
func (c *Cache) HarvestSweetBerryBush(x, y, z int, rng *rand.Rand) (berries int, res BlockUpdateResult) {
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok || info.Name != "minecraft:sweet_berry_bush" {
		return 0, res
	}
	age, err := strconv.Atoi(info.Properties["age"])
	if err != nil || age < 2 {
		return 0, res
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	berries = 1 + rng.Intn(2)
	if age == 3 {
		berries++
	}
	if resetState, ok := withStateProperty(state, "age", "1"); ok {
		c.setBlockRecorded(x, y, z, resetState, &res)
	}
	return berries, res
}

// ---------------------------------------------------------------------------
// Sugar Cane, Cactus, Bamboo & Kelp Growth
// ---------------------------------------------------------------------------

func (c *Cache) randomTickSugarCane(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
		return
	}
	height := 1
	for y-height >= c.minY() && isBlockNamed(c.GetBlock(x, y-height, z), "minecraft:sugar_cane") {
		height++
	}
	if height >= 3 {
		return
	}
	age, _ := strconv.Atoi(info.Properties["age"])
	if age >= 15 {
		freshCane, ok := nameToStateID("minecraft:sugar_cane", map[string]string{"age": "0"})
		if !ok {
			return
		}
		c.setBlockRecorded(x, y+1, z, freshCane, res)
		c.setBlockRecorded(x, y, z, freshCane, res)
	} else {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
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

func (c *Cache) randomTickCactus(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
		return
	}
	height := 1
	for y-height >= c.minY() && isBlockNamed(c.GetBlock(x, y-height, z), "minecraft:cactus") {
		height++
	}
	age, _ := strconv.Atoi(info.Properties["age"])
	if height >= CactusMaxHeight && age >= 15 {
		return
	}
	if age == CactusAttemptFlowerAge && c.canCactusSurviveAt(x, y+1, z) {
		chance := CactusFlowerSmallChance
		if height >= CactusMaxHeight {
			chance = CactusFlowerTallChance
		}
		if rng.Float64() <= chance {
			if flowerState, ok := nameToStateID("minecraft:cactus_flower", nil); ok {
				c.setBlockRecorded(x, y+1, z, flowerState, res)
			}
		}
	} else if age >= 15 && height < CactusMaxHeight {
		freshCactus, ok := nameToStateID("minecraft:cactus", map[string]string{"age": "0"})
		if !ok {
			return
		}
		c.setBlockRecorded(x, y+1, z, freshCactus, res)
		c.setBlockRecorded(x, y, z, freshCactus, res)
		c.runNeighborSupportPass(x, y+1, z, res)
		return
	}
	if age < 15 {
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
	}
}

func (c *Cache) randomTickBamboo(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
		return
	}
	if c.RawBrightnessAt(x, y+1, z) < 9 || rng.Intn(3) != 0 {
		return
	}
	if info.Name == "minecraft:bamboo_sapling" {
		baseBamboo, okBase := nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "none", "stage": "0"})
		topBamboo, okTop := nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "small", "stage": "0"})
		if okBase && okTop {
			c.setBlockRecorded(x, y, z, baseBamboo, res)
			c.setBlockRecorded(x, y+1, z, topBamboo, res)
		}
		return
	}
	if info.Properties["stage"] != "0" {
		return
	}
	height := 1
	for y-height >= c.minY() && isBlockNamed(c.GetBlock(x, y-height, z), "minecraft:bamboo") {
		height++
		if height >= 16 {
			return
		}
	}
	c.growBambooOneStep(x, y, z, height, rng, res)
}

func (c *Cache) growBambooOneStep(x, y, z, height int, rng *rand.Rand, res *BlockUpdateResult) bool {
	if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
		return false
	}
	age := "0"
	if height >= 3 {
		age = "1"
	}
	stage := "0"
	if height >= 11 && rng.Intn(2) == 0 || height >= 15 {
		stage = "1"
	}
	leaves := "small"
	if height >= 4 {
		leaves = "large"
	}
	topState, ok := nameToStateID("minecraft:bamboo", map[string]string{
		"age":    age,
		"leaves": leaves,
		"stage":  stage,
	})
	if !ok {
		return false
	}
	c.setBlockRecorded(x, y+1, z, topState, res)
	return true
}

func (c *Cache) growBambooWithBonemeal(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) bool {
	// Walk to the top of the bamboo column.
	topY := y
	if isBlockNamed(c.GetBlock(x, topY, z), "minecraft:bamboo_sapling") {
		if topY+1 >= c.maxY() || !isAirState(c.GetBlock(x, topY+1, z)) {
			return false
		}
		baseBamboo, okBase := nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "none", "stage": "0"})
		topBamboo, okTop := nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "small", "stage": "0"})
		if okBase && okTop {
			c.setBlockRecorded(x, topY, z, baseBamboo, res)
			c.setBlockRecorded(x, topY+1, z, topBamboo, res)
			return true
		}
		return false
	}
	for topY+1 < c.maxY() && isBlockNamed(c.GetBlock(x, topY+1, z), "minecraft:bamboo") {
		topY++
	}
	height := 1
	for topY-height >= c.minY() && isBlockNamed(c.GetBlock(x, topY-height, z), "minecraft:bamboo") {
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

func (c *Cache) randomTickKelp(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	age, _ := strconv.Atoi(info.Properties["age"])
	if age >= 25 || y+1 >= c.maxY() {
		return
	}
	above := c.GetBlock(x, y+1, z)
	if !isSourceWater(above) {
		return
	}
	if rng.Float64() < 0.14 {
		plantState, okPlant := nameToStateID("minecraft:kelp_plant", nil)
		tipState, okTip := nameToStateID("minecraft:kelp", map[string]string{"age": strconv.Itoa(age + 1)})
		if okPlant && okTip {
			c.setBlockRecorded(x, y, z, plantState, res)
			c.setBlockRecorded(x, y+1, z, tipState, res)
		}
	}
}

func (c *Cache) growKelpWithBonemeal(x, y, z int, res *BlockUpdateResult) bool {
	topY := y
	for topY+1 < c.maxY() && (isBlockNamed(c.GetBlock(x, topY+1, z), "minecraft:kelp") || isBlockNamed(c.GetBlock(x, topY+1, z), "minecraft:kelp_plant")) {
		topY++
	}
	if topY+1 >= c.maxY() || !isSourceWater(c.GetBlock(x, topY+1, z)) {
		return false
	}
	topState := c.GetBlock(x, topY, z)
	topInfo, ok := stateByID(topState)
	if !ok {
		return false
	}
	age, _ := strconv.Atoi(topInfo.Properties["age"])
	if age >= 25 {
		return false
	}
	plantState, okPlant := nameToStateID("minecraft:kelp_plant", nil)
	tipState, okTip := nameToStateID("minecraft:kelp", map[string]string{"age": strconv.Itoa(age + 1)})
	if !okPlant || !okTip {
		return false
	}
	c.setBlockRecorded(x, topY, z, plantState, res)
	c.setBlockRecorded(x, topY+1, z, tipState, res)
	return true
}

func isSourceWater(state uint16) bool {
	if state == StateWater {
		return true
	}
	info, ok := stateByID(state)
	return ok && info.Name == "minecraft:water" && info.Properties["level"] == "0"
}

// canCactusSurviveAt reports whether a `minecraft:cactus` block can survive at
// (x, y, z): requires `cactus`, `sand`, or `red_sand` below and no solid,
// cactus, or lava horizontal neighbors (`CactusBlock.canSurvive`).
func (c *Cache) canCactusSurviveAt(x, y, z int) bool {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return false
	}
	below := c.GetBlock(x, y-1, z)
	if !isBlockNamed(below, "minecraft:cactus") && !isBlockNamed(below, "minecraft:sand") && !isBlockNamed(below, "minecraft:red_sand") {
		return false
	}
	for _, off := range horizontalOffsets {
		h := c.GetBlock(x+off[0], y, z+off[2])
		if isSolidState(h) || isBlockNamed(h, "minecraft:cactus") || isLavaBlock(h) {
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
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	age, _ := strconv.Atoi(info.Properties["age"])
	switch info.Name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes":
		return age >= 7
	case "minecraft:beetroots":
		return age >= 3
	default:
		return false
	}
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
