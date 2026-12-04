// Bone meal application, grass and mycelium turf spread, mushroom spread,
// eyeblossom day/night cycles, sea pickle placement and stacking, and
// beehive, bee nest, and honey block helpers.

package world

import (
	"math"
	"math/rand"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Bone Meal
// ---------------------------------------------------------------------------

// CanBoneMeal reports whether state is a valid bonemeal target that can still
// grow or spread (e.g. non-mature crops/stems/cocoa/berry bushes, saplings,
// grass_block, mushrooms, bamboo, kelp).
func CanBoneMeal(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:melon_stem", "minecraft:pumpkin_stem":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 7
	case "minecraft:beetroots", "minecraft:sweet_berry_bush":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 3
	case "minecraft:torchflower_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age <= 1
	case "minecraft:pitcher_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 4
	case "minecraft:cocoa":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 2
	case "minecraft:mangrove_propagule":
		if info.Properties["hanging"] == "true" {
			age, err := strconv.Atoi(info.Properties["age"])
			return err == nil && age < 4
		}
		return true
	case "minecraft:grass_block",
		"minecraft:moss_block", "minecraft:pale_moss_block",
		"minecraft:crimson_nylium", "minecraft:warped_nylium", "minecraft:netherrack",
		"minecraft:rooted_dirt",
		"minecraft:crimson_fungus", "minecraft:warped_fungus",
		"minecraft:glow_lichen", "minecraft:pale_hanging_moss",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:mangrove_leaves",
		"minecraft:bamboo_sapling", "minecraft:bamboo",
		"minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:brown_mushroom", "minecraft:red_mushroom",
		"minecraft:short_grass", "minecraft:fern",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush",
		"minecraft:seagrass",
		"minecraft:pink_petals", "minecraft:wildflowers",
		"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
		"minecraft:small_dripleaf", "minecraft:big_dripleaf", "minecraft:big_dripleaf_stem":
		return true
	case "minecraft:sea_pickle":
		return info.Properties["waterlogged"] == "true"
	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		return !CaveVinesHasBerries(state)
	}
	return strings.HasSuffix(info.Name, "_sapling")
}

// BoneMealDropsForBlock returns any item drops produced directly when bone meal
// is applied to state (e.g. 1x tall flower on sunflower/lilac/rose_bush/peony,
// or 1x pink_petals/wildflowers when flower_amount is already 4).
func BoneMealDropsForBlock(state uint16) []ItemStack {
	info, ok := stateByID(state)
	if !ok {
		return nil
	}
	switch info.Name {
	case "minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony":
		return []ItemStack{NewNamedItemStack(info.Name, 1)}
	case "minecraft:pink_petals", "minecraft:wildflowers":
		if info.Properties["flower_amount"] == "4" {
			return []ItemStack{NewNamedItemStack(info.Name, 1)}
		}
	}
	return nil
}

// ApplyBoneMeal applies bone meal to the block at (x, y, z). It returns
// consumed=true if the block accepted the bone meal (even when a probabilistic
// roll such as beetroot's 75% or sapling's 45% did not advance the block state
// on this click, matching vanilla Minecraft).
func (c *Cache) ApplyBoneMeal(x, y, z int, rng *rand.Rand) (consumed bool, res BlockUpdateResult) {
	if y < c.minY() || y >= c.maxY() {
		return false, res
	}
	if rng == nil {
		fs := c.farmingState()
		fs.mu.Lock()
		rng = rand.New(rand.NewSource(fs.rng.Int63()))
		fs.mu.Unlock()
	}
	state := c.GetBlock(x, y, z)
	if !CanBoneMeal(state) {
		return false, res
	}
	info, ok := stateByID(state)
	if !ok {
		return false, res
	}

	switch info.Name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:melon_stem", "minecraft:pumpkin_stem":
		age, _ := strconv.Atoi(info.Properties["age"])
		newAge := age + 2 + rng.Intn(4) // +2..5
		if newAge > 7 {
			newAge = 7
		}
		if nextState, ok := withStateProperty(state, "age", strconv.Itoa(newAge)); ok {
			c.setBlockRecorded(x, y, z, nextState, &res)
		}
		return true, res

	case "minecraft:beetroots":
		age, _ := strconv.Atoi(info.Properties["age"])
		if rng.Float64() < 0.75 && age < 3 {
			if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
				c.setBlockRecorded(x, y, z, nextState, &res)
			}
		}
		return true, res

	case "minecraft:torchflower_crop":
		c.advanceTorchflowerCropAt(x, y, z, state, info, &res)
		return true, res

	case "minecraft:pitcher_crop":
		lowerY := y
		if info.Properties["half"] == "upper" {
			lowerY = y - 1
		}
		if lowerY < c.minY() {
			return false, res
		}
		lInfo, ok := stateByID(c.GetBlock(x, lowerY, z))
		if !ok || lInfo.Name != "minecraft:pitcher_crop" || lInfo.Properties["half"] != "lower" {
			return false, res
		}
		age, err := strconv.Atoi(lInfo.Properties["age"])
		if err != nil || age >= 4 {
			return false, res
		}
		if !c.advancePitcherCropAt(x, lowerY, z, age+1, &res) {
			return false, res
		}
		return true, res

	case "minecraft:cocoa":
		age, _ := strconv.Atoi(info.Properties["age"])
		if age < 2 {
			if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
				c.setBlockRecorded(x, y, z, nextState, &res)
			}
		}
		return true, res

	case "minecraft:sweet_berry_bush":
		age, _ := strconv.Atoi(info.Properties["age"])
		if age < 3 {
			if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
				c.setBlockRecorded(x, y, z, nextState, &res)
			}
		}
		return true, res

	case "minecraft:mangrove_propagule":
		if info.Properties["hanging"] == "true" {
			age, err := strconv.Atoi(info.Properties["age"])
			if err != nil || age >= 4 {
				return false, res
			}
			if nextState, ok := withStateProperty(state, "age", strconv.Itoa(age+1)); ok {
				c.setBlockRecorded(x, y, z, nextState, &res)
			}
			return true, res
		}
		if rng.Float64() < 0.45 {
			c.AdvanceSapling(x, y, z, rng, &res)
		}
		return true, res

	case "minecraft:mangrove_leaves":
		if y <= c.minY() {
			return false, res
		}
		below := c.GetBlock(x, y-1, z)
		wl := "false"
		if isSourceWater(below) {
			wl = "true"
		} else if !isAirState(below) {
			return false, res
		}
		propState, ok := nameToStateID("minecraft:mangrove_propagule", map[string]string{
			"age":         "0",
			"hanging":     "true",
			"stage":       "0",
			"waterlogged": wl,
		})
		if !ok {
			return false, res
		}
		c.setBlockRecorded(x, y-1, z, propState, &res)
		return true, res

	case "minecraft:azalea", "minecraft:flowering_azalea":
		if rng.Float64() < 0.45 {
			c.AdvanceSapling(x, y, z, rng, &res)
		}
		return true, res

	case "minecraft:short_grass", "minecraft:fern":
		if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
			return false, res
		}
		tallName := "minecraft:tall_grass"
		if info.Name == "minecraft:fern" {
			tallName = "minecraft:large_fern"
		}
		lowerSt, okL := nameToStateID(tallName, map[string]string{"half": "lower"})
		upperSt, okU := nameToStateID(tallName, map[string]string{"half": "upper"})
		if !okL || !okU {
			return false, res
		}
		c.setBlockRecorded(x, y, z, lowerSt, &res)
		c.setBlockRecorded(x, y+1, z, upperSt, &res)
		return true, res

	case "minecraft:short_dry_grass":
		if tallSt, ok := nameToStateID("minecraft:tall_dry_grass", nil); ok {
			c.setBlockRecorded(x, y, z, tallSt, &res)
			return true, res
		}
		return false, res

	case "minecraft:tall_dry_grass", "minecraft:bush":
		spreadName := info.Name
		if info.Name == "minecraft:tall_dry_grass" {
			spreadName = "minecraft:short_dry_grass"
		}
		spreadSt, ok := nameToStateID(spreadName, nil)
		if !ok {
			return false, res
		}
		for i := 0; i < 16; i++ {
			tx := x + rng.Intn(3) - 1
			ty := y + rng.Intn(3) - 1
			tz := z + rng.Intn(3) - 1
			if ty <= c.minY() || ty >= c.maxY() || !isAirState(c.GetBlock(tx, ty, tz)) {
				continue
			}
			if canPlantSurviveOn(spreadName, c.GetBlock(tx, ty-1, tz)) {
				c.setBlockRecorded(tx, ty, tz, spreadSt, &res)
				break
			}
		}
		return true, res

	case "minecraft:seagrass":
		if y+1 >= c.maxY() || !isSourceWater(c.GetBlock(x, y+1, z)) {
			return false, res
		}
		lowerSt, okL := nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "lower"})
		upperSt, okU := nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "upper"})
		if !okL || !okU {
			return false, res
		}
		c.setBlockRecorded(x, y, z, lowerSt, &res)
		c.setBlockRecorded(x, y+1, z, upperSt, &res)
		return true, res

	case "minecraft:sea_pickle":
		if info.Properties["waterlogged"] != "true" {
			return false, res
		}
		if y <= c.minY() || !IsLiveCoralBlock(c.GetBlock(x, y-1, z)) {
			return true, res
		}
		// Vanilla SeaPickleBlock.performBonemeal:
		// 1. Scans the 5x5 horizontal diamond around (x, y, z) (jSpan = 1, 3, 5, 3, 1
		//    for i = 0..4, ty in y..y-1), placing 1..4 waterlogged sea pickles in
		//    source water above live coral blocks with 1/6 probability.
		// 2. Sets the target sea_pickle at (x, y, z) to pickles=4, waterlogged=true.
		jSpan := 1
		count := 0
		baseX := x - 2
		for i := 0; i < 5; i++ {
			for j := 0; j < jSpan; j++ {
				topY := y + 2 - 1
				for ty := topY - 2; ty < topY; ty++ {
					tx := baseX + i
					tz := z - count + j
					if tx == x && ty == y && tz == z {
						continue
					}
					if ty <= c.minY() || ty >= c.maxY() {
						continue
					}
					if rng.Intn(6) == 0 && isSourceWater(c.GetBlock(tx, ty, tz)) && IsLiveCoralBlock(c.GetBlock(tx, ty-1, tz)) {
						pickles := strconv.Itoa(1 + rng.Intn(4))
						if spreadPickle, ok := nameToStateID("minecraft:sea_pickle", map[string]string{"pickles": pickles, "waterlogged": "true"}); ok {
							c.setBlockRecorded(tx, ty, tz, spreadPickle, &res)
						}
					}
				}
			}
			if count < 2 {
				jSpan += 2
				count++
			} else {
				jSpan -= 2
				count--
			}
		}
		if fullPickle, ok := nameToStateID("minecraft:sea_pickle", map[string]string{"pickles": "4", "waterlogged": "true"}); ok {
			c.setBlockRecorded(x, y, z, fullPickle, &res)
		}
		return true, res

	case "minecraft:pink_petals", "minecraft:wildflowers":
		amt, _ := strconv.Atoi(info.Properties["flower_amount"])
		if amt < 4 {
			if nextSt, ok := withStateProperty(state, "flower_amount", strconv.Itoa(amt+1)); ok {
				c.setBlockRecorded(x, y, z, nextSt, &res)
			}
		}
		return true, res

	case "minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony":
		return true, res

	case "minecraft:small_dripleaf":
		facing := info.Properties["facing"]
		if facing == "" {
			facing = "north"
		}
		bottomY := y
		if info.Properties["half"] == "upper" {
			bottomY = y - 1
		}
		if bottomY < c.minY() || bottomY+1 >= c.maxY() {
			return false, res
		}
		wl0 := strconv.FormatBool(hasWaterFluid(c.GetBlock(x, bottomY, z)))
		wl1 := strconv.FormatBool(hasWaterFluid(c.GetBlock(x, bottomY+1, z)))
		stemSt, okS := nameToStateID("minecraft:big_dripleaf_stem", map[string]string{"facing": facing, "waterlogged": wl0})
		headSt, okH := nameToStateID("minecraft:big_dripleaf", map[string]string{"facing": facing, "tilt": "none", "waterlogged": wl1})
		if !okS || !okH {
			return false, res
		}
		c.setBlockRecorded(x, bottomY, z, stemSt, &res)
		c.setBlockRecorded(x, bottomY+1, z, headSt, &res)
		return true, res

	case "minecraft:big_dripleaf", "minecraft:big_dripleaf_stem":
		topY := y
		for topY+1 < c.maxY() && (isBlockNamed(c.GetBlock(x, topY+1, z), "minecraft:big_dripleaf") || isBlockNamed(c.GetBlock(x, topY+1, z), "minecraft:big_dripleaf_stem")) {
			topY++
		}
		if topY+1 >= c.maxY() {
			return false, res
		}
		above := c.GetBlock(x, topY+1, z)
		if !isAirState(above) && !isSourceWater(above) {
			return false, res
		}
		topInfo, ok := stateByID(c.GetBlock(x, topY, z))
		if !ok {
			return false, res
		}
		facing := topInfo.Properties["facing"]
		if facing == "" {
			facing = "north"
		}
		wlCur := topInfo.Properties["waterlogged"]
		if wlCur == "" {
			wlCur = "false"
		}
		wlAbove := strconv.FormatBool(isSourceWater(above))
		stemSt, okS := nameToStateID("minecraft:big_dripleaf_stem", map[string]string{"facing": facing, "waterlogged": wlCur})
		headSt, okH := nameToStateID("minecraft:big_dripleaf", map[string]string{"facing": facing, "tilt": "none", "waterlogged": wlAbove})
		if !okS || !okH {
			return false, res
		}
		c.setBlockRecorded(x, topY, z, stemSt, &res)
		c.setBlockRecorded(x, topY+1, z, headSt, &res)
		return true, res

	case "minecraft:grass_block":
		if y+1 >= c.maxY() || !isAirState(c.GetBlock(x, y+1, z)) {
			return false, res
		}
		c.bonemealGrassBlock(x, y, z, rng, &res)
		return true, res

	case "minecraft:bamboo_sapling", "minecraft:bamboo":
		if !c.growBambooWithBonemeal(x, y, z, rng, &res) {
			return false, res
		}
		return true, res

	case "minecraft:kelp", "minecraft:kelp_plant":
		if !c.growKelpWithBonemeal(x, y, z, &res) {
			return false, res
		}
		return true, res

	case "minecraft:brown_mushroom", "minecraft:red_mushroom":
		if rng.Float64() < 0.40 {
			c.growHugeMushroom(x, y, z, info.Name, rng, &res)
		}
		return true, res

	case "minecraft:moss_block", "minecraft:pale_moss_block":
		if !c.BoneMealMossBlockAt(x, y, z, info.Name, rng, &res) {
			return false, res
		}
		return true, res

	case "minecraft:crimson_nylium", "minecraft:warped_nylium":
		if !c.BoneMealNyliumAt(x, y, z, info.Name, rng, &res) {
			return false, res
		}
		return true, res

	case "minecraft:netherrack":
		if !c.BoneMealNetherrackAt(x, y, z, rng, &res) {
			return false, res
		}
		return true, res

	case "minecraft:rooted_dirt":
		if !c.BoneMealRootedDirtAt(x, y, z, &res) {
			return false, res
		}
		return true, res

	case "minecraft:crimson_fungus":
		if y <= c.minY() || !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:crimson_nylium") {
			return false, res
		}
		if rng.Float64() < 0.40 {
			c.GrowHugeFungusAt(x, y, z, info.Name, rng, &res)
		}
		return true, res

	case "minecraft:warped_fungus":
		if y <= c.minY() || !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:warped_nylium") {
			return false, res
		}
		if rng.Float64() < 0.40 {
			c.GrowHugeFungusAt(x, y, z, info.Name, rng, &res)
		}
		return true, res

	case "minecraft:glow_lichen":
		ok, upd := c.BoneMealGlowLichenAt(x, y, z)
		res.merge(upd)
		return ok, res

	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		_, upd, ok := c.BoneMealCaveVinesAt(x, y, z)
		res.merge(upd)
		return ok, res

	case "minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant":
		n, upd := c.BoneMealNetherVinesAt(x, y, z, 0, rng)
		res.merge(upd)
		return n > 0, res

	case "minecraft:pale_hanging_moss":
		ok, upd := c.BoneMealPaleHangingMossAt(x, y, z)
		res.merge(upd)
		return ok, res
	}

	if strings.HasSuffix(info.Name, "_sapling") {
		if rng.Float64() < 0.45 {
			c.AdvanceSapling(x, y, z, rng, &res)
		}
		return true, res
	}
	return false, res
}

var bonemealFlowers = []string{
	"minecraft:dandelion",
	"minecraft:poppy",
	"minecraft:azure_bluet",
	"minecraft:oxeye_daisy",
	"minecraft:cornflower",
}

func (c *Cache) bonemealGrassBlock(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) {
	shortGrass, okGrass := nameToStateID("minecraft:short_grass", nil)
	if !okGrass {
		return
	}
	tallLower, okTallL := nameToStateID("minecraft:tall_grass", map[string]string{"half": "lower"})
	tallUpper, okTallU := nameToStateID("minecraft:tall_grass", map[string]string{"half": "upper"})

	for i := 0; i < 64; i++ {
		tx, ty, tz := x, y+1, z
		valid := true
		for step := 0; step < i/16; step++ {
			tx += rng.Intn(3) - 1
			ty += (rng.Intn(3) - 1) * rng.Intn(3) / 2
			tz += rng.Intn(3) - 1
			if !isBlockNamed(c.GetBlock(tx, ty-1, tz), "minecraft:grass_block") || isSolidState(c.GetBlock(tx, ty, tz)) {
				valid = false
				break
			}
		}
		if !valid || ty < c.minY() || ty >= c.maxY() {
			continue
		}
		cur := c.GetBlock(tx, ty, tz)
		if !isAirState(cur) {
			continue
		}
		if !isBlockNamed(c.GetBlock(tx, ty-1, tz), "minecraft:grass_block") {
			continue
		}
		if rng.Intn(8) == 0 {
			flowerName := bonemealFlowers[rng.Intn(len(bonemealFlowers))]
			if flowerState, ok := nameToStateID(flowerName, nil); ok {
				c.setBlockRecorded(tx, ty, tz, flowerState, res)
			}
		} else if rng.Intn(5) == 0 && okTallL && okTallU && ty+1 < c.maxY() && isAirState(c.GetBlock(tx, ty+1, tz)) {
			c.setBlockRecorded(tx, ty, tz, tallLower, res)
			c.setBlockRecorded(tx, ty+1, tz, tallUpper, res)
		} else {
			c.setBlockRecorded(tx, ty, tz, shortGrass, res)
		}
	}
}

// ---------------------------------------------------------------------------
// Grass & Mycelium Spread
// ---------------------------------------------------------------------------

// canTurfSurviveUnder reports whether grass_block or mycelium at (x, y, z) can
// stay alive under the block at (x, y+1, z) (SpreadingSnowyDirtBlock.canBeGrass).
func (c *Cache) canTurfSurviveUnder(x, y, z int) bool {
	if y+1 >= c.maxY() {
		return true
	}
	above := c.GetBlock(x, y+1, z)
	if isAirState(above) {
		return true
	}
	if aInfo, ok := stateByID(above); ok && aInfo.Name == "minecraft:snow" && aInfo.Properties["layers"] == "1" {
		return true
	}
	if hasWaterFluid(above) || isLavaBlock(above) {
		return false
	}
	if lightOpacity(above) >= 15 || isFullOpaqueTurfCover(above) {
		return false
	}
	return true
}

func isFullOpaqueTurfCover(state uint16) bool {
	if isAirState(state) {
		return false
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	if isPlantRequiringSoil(info.Name) || isDoubleHeightBlock(info.Name) ||
		requiresFloorSupport(info.Name, info.Properties) {
		return false
	}
	if strings.HasSuffix(info.Name, "_glass") || strings.HasSuffix(info.Name, "_leaves") ||
		strings.HasSuffix(info.Name, "_fence") || strings.HasSuffix(info.Name, "_fence_gate") ||
		strings.HasSuffix(info.Name, "_wall") || strings.HasSuffix(info.Name, "_bars") ||
		strings.HasSuffix(info.Name, "_pane") || strings.HasSuffix(info.Name, "_trapdoor") {
		return false
	}
	switch info.Name {
	case "minecraft:glass", "minecraft:tinted_glass", "minecraft:ice",
		"minecraft:slime_block", "minecraft:honey_block", "minecraft:farmland", "minecraft:FARMLAND",
		"minecraft:moving_piston", "minecraft:piston_head",
		"minecraft:chest", "minecraft:ender_chest", "minecraft:trapped_chest",
		"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:enchanting_table", "minecraft:brewing_stand", "minecraft:grindstone",
		"minecraft:lectern", "minecraft:hopper", "minecraft:cauldron",
		"minecraft:lantern", "minecraft:soul_lantern", "minecraft:bell":
		return false
	}
	return isSolidState(state)
}

func (c *Cache) randomTickSpreadingTurf(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if !c.canTurfSurviveUnder(x, y, z) {
		c.setBlockRecorded(x, y, z, StateDirt, res)
		return
	}
	if c.RawBrightnessAt(x, y+1, z) < 9 {
		return
	}
	for i := 0; i < 4; i++ {
		tx := x + rng.Intn(3) - 1
		ty := y + rng.Intn(5) - 3
		tz := z + rng.Intn(3) - 1
		if ty < c.minY() || ty+1 >= c.maxY() {
			continue
		}
		if !isBlockNamed(c.GetBlock(tx, ty, tz), "minecraft:dirt") {
			continue
		}
		if !c.canTurfSurviveUnder(tx, ty, tz) {
			continue
		}
		if c.RawBrightnessAt(tx, ty+1, tz) < 4 {
			continue
		}
		aboveTarget := c.GetBlock(tx, ty+1, tz)
		if hasWaterFluid(aboveTarget) || isLavaBlock(aboveTarget) {
			continue
		}
		snowy := "false"
		if isSnowBlockOrLayer(aboveTarget) {
			snowy = "true"
		}
		if spreadState, ok := nameToStateID(info.Name, map[string]string{"snowy": snowy}); ok {
			c.setBlockRecorded(tx, ty, tz, spreadState, res)
		}
	}
}

// ---------------------------------------------------------------------------
// Mushroom Spread (`MushroomBlock.randomTick` & `canSurvive`)
// ---------------------------------------------------------------------------

// MushroomMaxSpreadBrightness is the maximum raw brightness (< 13, i.e. 0..12)
// under which a mushroom can survive on a normal solid block when the block
// below is not in `#minecraft:overrides_mushroom_light_requirement`.
const MushroomMaxSpreadBrightness = 13

// MushroomMaxClusterCount is the maximum number of same-type mushrooms allowed
// in the 9x3x9 box (`[-4..4] x [-1..1] x [-4..4]`) around a mushroom for it to
// spread during a random tick (`MushroomBlock.randomTick`).
const MushroomMaxClusterCount = 5

// IsMushroomLightOverrideSoil reports whether state belongs to
// `#minecraft:overrides_mushroom_light_requirement` (`mycelium`, `podzol`,
// `crimson_nylium`, `warped_nylium`).
func IsMushroomLightOverrideSoil(state uint16) bool {
	if state == StateMycelium {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:mycelium", "minecraft:podzol", "minecraft:crimson_nylium", "minecraft:warped_nylium":
		return true
	}
	return false
}

// CanMushroomSurviveAt reports whether `minecraft:brown_mushroom` or
// `minecraft:red_mushroom` can survive at (x, y, z) (`MushroomBlock.canSurvive`):
//   - Requires y in bounds (`y > minY && y < maxY`).
//   - If the block at (x, y-1, z) is in `#minecraft:overrides_mushroom_light_requirement`,
//     survives at any light level.
//   - Otherwise requires `RawBrightnessAt(x, y, z) < 13` and a solid full block below.
func (c *Cache) CanMushroomSurviveAt(x, y, z int) bool {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return false
	}
	below := c.GetBlock(x, y-1, z)
	if IsMushroomLightOverrideSoil(below) {
		return true
	}
	return c.RawBrightnessAt(x, y, z) < MushroomMaxSpreadBrightness && isSturdySupportBlock(below)
}

func (c *Cache) randomTickMushroom(x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if rng.Intn(25) != 0 {
		return
	}
	info, ok := stateByID(state)
	if !ok || (info.Name != "minecraft:brown_mushroom" && info.Name != "minecraft:red_mushroom") {
		return
	}

	remaining := MushroomMaxClusterCount
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			for dy := -1; dy <= 1; dy++ {
				ny := y + dy
				if ny < c.minY() || ny >= c.maxY() {
					continue
				}
				if isBlockNamed(c.GetBlock(x+dx, ny, z+dz), info.Name) {
					remaining--
					if remaining <= 0 {
						return
					}
				}
			}
		}
	}

	px, py, pz := x, y, z
	cx := px + rng.Intn(3) - 1
	cy := py + rng.Intn(2) - rng.Intn(2)
	cz := pz + rng.Intn(3) - 1
	for k := 0; k < 4; k++ {
		if cy > c.minY() && cy < c.maxY() && isAirState(c.GetBlock(cx, cy, cz)) && c.CanMushroomSurviveAt(cx, cy, cz) {
			px, py, pz = cx, cy, cz
		}
		cx = px + rng.Intn(3) - 1
		cy = py + rng.Intn(2) - rng.Intn(2)
		cz = pz + rng.Intn(3) - 1
	}
	if cy > c.minY() && cy < c.maxY() && isAirState(c.GetBlock(cx, cy, cz)) && c.CanMushroomSurviveAt(cx, cy, cz) {
		c.setBlockRecorded(cx, cy, cz, state, res)
	}
}

// ---------------------------------------------------------------------------
// Eyeblossom (`open_eyeblossom`, `closed_eyeblossom`, potted variants)
// ---------------------------------------------------------------------------

// IsEyeblossomBlock reports whether state is `minecraft:open_eyeblossom`,
// `minecraft:closed_eyeblossom`, `minecraft:potted_open_eyeblossom`, or
// `minecraft:potted_closed_eyeblossom`.
func IsEyeblossomBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:potted_open_eyeblossom", "minecraft:potted_closed_eyeblossom":
		return true
	}
	return false
}

// RandomTickEyeblossomAt executes an eyeblossom random tick at (x, y, z) for
// the given day/night state (`isNight == true` opens closed_eyeblossom;
// `isNight == false` closes open_eyeblossom), and for non-potted eyeblossoms
// schedules wave cascade ticks on matching eyeblossoms in the 7x5x7
// (`[-3..3] x [-2..2] x [-3..3]`) box (`EyeblossomBlock.tryChangingState`).
func (c *Cache) RandomTickEyeblossomAt(x, y, z int, isNight bool, rng *rand.Rand) (changed bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, res
	}
	c.SetDayTimeIsNight(isNight)
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return false, res
	}
	changed = c.tryChangeEyeblossomState(x, y, z, state, info, isNight, true, rng, &res)
	return changed, res
}

func (c *Cache) randomTickEyeblossom(x, y, z int, state uint16, info stateName, isNight bool, rng *rand.Rand, res *BlockUpdateResult) {
	c.tryChangeEyeblossomState(x, y, z, state, info, isNight, true, rng, res)
}

func (c *Cache) stepEyeblossomUpdate(x, y, z int, res *BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return
	}
	switch info.Name {
	case "minecraft:open_eyeblossom", "minecraft:closed_eyeblossom":
		fs := c.farmingState()
		fs.mu.Lock()
		isNight := fs.isNight
		rng := rand.New(rand.NewSource(fs.rng.Int63()))
		fs.mu.Unlock()
		c.tryChangeEyeblossomState(x, y, z, state, info, isNight, false, rng, res)
	}
}

func (c *Cache) tryChangeEyeblossomState(x, y, z int, state uint16, info stateName, isNight, cascade bool, rng *rand.Rand, res *BlockUpdateResult) bool {
	// Vanilla EyeblossomBlock / FlowerPotBlock: only changes state in natural dimensions (Overworld).
	if dim := c.FireDimension(); dim == DimensionNether || dim == DimensionEnd {
		return false
	}
	var isOpen bool
	var targetName string
	isPotted := false
	switch info.Name {
	case "minecraft:open_eyeblossom":
		isOpen = true
		targetName = "minecraft:closed_eyeblossom"
	case "minecraft:closed_eyeblossom":
		isOpen = false
		targetName = "minecraft:open_eyeblossom"
	case "minecraft:potted_open_eyeblossom":
		isOpen = true
		isPotted = true
		targetName = "minecraft:potted_closed_eyeblossom"
	case "minecraft:potted_closed_eyeblossom":
		isOpen = false
		isPotted = true
		targetName = "minecraft:potted_open_eyeblossom"
	default:
		return false
	}
	if isOpen == isNight {
		return false
	}
	nextState, ok := nameToStateID(targetName, nil)
	if !ok {
		return false
	}
	if !c.setBlockRecorded(x, y, z, nextState, res) {
		return false
	}
	if cascade && !isPotted {
		if rng == nil {
			rng = rand.New(rand.NewSource(1))
		}
		for dy := -2; dy <= 2; dy++ {
			ny := y + dy
			if ny < c.minY() || ny >= c.maxY() {
				continue
			}
			for dz := -3; dz <= 3; dz++ {
				for dx := -3; dx <= 3; dx++ {
					if dx == 0 && dy == 0 && dz == 0 {
						continue
					}
					nx, nz := x+dx, z+dz
					if c.GetBlock(nx, ny, nz) != state {
						continue
					}
					dist := math.Sqrt(float64(dx*dx + dy*dy + dz*dz))
					minDelay := int(dist * 5.0)
					maxDelay := int(dist * 10.0)
					delay := minDelay
					if maxDelay > minDelay {
						delay += rng.Intn(maxDelay - minDelay + 1)
					}
					if delay < 1 {
						delay = 1
					}
					c.ScheduleBlockUpdate(nx, ny, nz, UpdateRedstone, delay)
				}
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Sea Pickle Placement & Stacking (`SeaPickleBlock.getStateForPlacement`)
// ---------------------------------------------------------------------------

// PlaceOrStackSeaPickleAt places a new `minecraft:sea_pickle` (`pickles=1`) or
// increments an existing `minecraft:sea_pickle` (`pickles` 1 -> 2 -> 3 -> 4) at
// (x, y, z), setting `waterlogged` from target source water (`SeaPickleBlock`).
func (c *Cache) PlaceOrStackSeaPickleAt(x, y, z int) (newState uint16, ok bool, res BlockUpdateResult) {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return StateAir, false, res
	}
	cur := c.GetBlock(x, y, z)
	if info, okInfo := stateByID(cur); okInfo && info.Name == "minecraft:sea_pickle" {
		cnt, _ := strconv.Atoi(info.Properties["pickles"])
		if cnt < 1 {
			cnt = 1
		}
		if cnt >= 4 {
			return cur, false, res
		}
		next, okNext := withStateProperty(cur, "pickles", strconv.Itoa(cnt+1))
		if !okNext {
			return StateAir, false, res
		}
		applied, upd := c.ApplyBlockWithUpdates(x, y, z, next)
		return next, applied, upd
	}
	if !isAirState(cur) && !isSourceWater(cur) {
		return StateAir, false, res
	}
	wl := strconv.FormatBool(isSourceWater(cur))
	targetState, okSt := nameToStateID("minecraft:sea_pickle", map[string]string{
		"pickles":     "1",
		"waterlogged": wl,
	})
	if !okSt {
		return StateAir, false, res
	}
	if _, survives := c.evaluateBlockSurvival(x, y, z, targetState); !survives {
		return StateAir, false, res
	}
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, targetState)
	return targetState, applied, upd
}

// ---------------------------------------------------------------------------
// Beehive / Bee Nest & Honey Block Helpers (`BeehiveBlock` & `HoneyBlock`)
// ---------------------------------------------------------------------------

// BeehiveMaxHoneyLevel is the maximum `honey_level` property (5) on
// `minecraft:beehive` and `minecraft:bee_nest` (`BeehiveBlock.MAX_HONEY_LEVELS`).
const BeehiveMaxHoneyLevel = 5

// HoneyBlockFallDamageMultiplier is the fall damage multiplier (0.2, i.e. 80%
// reduction) when landing on `minecraft:honey_block` (`HoneyBlock.fallOn`).
const HoneyBlockFallDamageMultiplier = 0.2

// HoneyBlockMaxSlideDownYDelta is the terminal vertical velocity (`-0.05` pre-drag,
// `-0.049` post-drag) when an entity slides down the side of a `minecraft:honey_block`.
const HoneyBlockMaxSlideDownYDelta = -0.05

// IsBeehiveOrBeeNestBlock reports whether state is `minecraft:beehive` or
// `minecraft:bee_nest`.
func IsBeehiveOrBeeNestBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && (info.Name == "minecraft:beehive" || info.Name == "minecraft:bee_nest")
}

// BeehiveHoneyLevel returns the `honey_level` property (0..5) of a `beehive`
// or `bee_nest` block state.
func BeehiveHoneyLevel(state uint16) (int, bool) {
	info, ok := stateByID(state)
	if !ok || (info.Name != "minecraft:beehive" && info.Name != "minecraft:bee_nest") {
		return 0, false
	}
	lvl, err := strconv.Atoi(info.Properties["honey_level"])
	if err != nil || lvl < 0 || lvl > BeehiveMaxHoneyLevel {
		return 0, false
	}
	return lvl, true
}

// MakeBeehiveState constructs the state ID for `minecraft:beehive` or
// `minecraft:bee_nest` with the given `facing` and `honey_level` (clamped to 0..5).
func MakeBeehiveState(blockName, facing string, honeyLevel int) (uint16, bool) {
	norm := strings.ToLower(strings.TrimSpace(blockName))
	if norm != "" && !strings.HasPrefix(norm, "minecraft:") {
		norm = "minecraft:" + norm
	}
	if norm != "minecraft:beehive" && norm != "minecraft:bee_nest" {
		return StateAir, false
	}
	f := strings.ToLower(strings.TrimSpace(facing))
	switch f {
	case "north", "south", "west", "east":
	default:
		f = "north"
	}
	if honeyLevel < 0 {
		honeyLevel = 0
	}
	if honeyLevel > BeehiveMaxHoneyLevel {
		honeyLevel = BeehiveMaxHoneyLevel
	}
	return nameToStateID(norm, map[string]string{
		"facing":      f,
		"honey_level": strconv.Itoa(honeyLevel),
	})
}

// ResolveBeehivePlacementState returns the placement state for `beehive` or
// `bee_nest` facing opposite to `playerHorizontalFacing` (`BeehiveBlock.getStateForPlacement`).
func ResolveBeehivePlacementState(blockName, playerHorizontalFacing string, honeyLevel int) (uint16, bool) {
	var facing string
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
	return MakeBeehiveState(blockName, facing, honeyLevel)
}

// HarvestBeehiveAt harvests a full (`honey_level == 5`) `minecraft:beehive` or
// `minecraft:bee_nest` at (x, y, z) using `toolName` (`minecraft:shears` ->
// `3x minecraft:honeycomb`; `minecraft:glass_bottle` -> `1x minecraft:honey_bottle`),
// resets `honey_level` to `0`, and reports whether a lit campfire is underneath
// (`smokey == c.HasUnobstructedLitCampfireBelow(x, y, z, 5)`).
func (c *Cache) HarvestBeehiveAt(x, y, z int, toolName string) (harvested ItemStack, resetState uint16, smokey bool, ok bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return ItemStack{}, StateAir, false, false, res
	}
	cur := c.GetBlock(x, y, z)
	lvl, isHive := BeehiveHoneyLevel(cur)
	if !isHive || lvl < BeehiveMaxHoneyLevel {
		return ItemStack{}, StateAir, false, false, res
	}
	normTool := strings.ToLower(strings.TrimSpace(toolName))
	if normTool != "" && !strings.HasPrefix(normTool, "minecraft:") {
		normTool = "minecraft:" + normTool
	}
	switch normTool {
	case "minecraft:shears":
		harvested = NewNamedItemStack("minecraft:honeycomb", 3)
	case "minecraft:glass_bottle":
		harvested = NewNamedItemStack("minecraft:honey_bottle", 1)
	default:
		return ItemStack{}, StateAir, false, false, res
	}
	nextState, okSt := withStateProperty(cur, "honey_level", "0")
	if !okSt {
		return ItemStack{}, StateAir, false, false, res
	}
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, nextState)
	if !applied {
		return ItemStack{}, StateAir, false, false, res
	}
	return harvested, nextState, c.HasUnobstructedLitCampfireBelow(x, y, z, 5), true, upd
}

// IsHoneyBlock reports whether state is `minecraft:honey_block`.
func IsHoneyBlock(state uint16) bool {
	return isBlockNamed(state, "minecraft:honey_block")
}

// IsEntitySlidingDownHoneyBlock reports whether an entity at `(ex, ey, ez)`
// with half-width `bbHalfWidth` and vertical velocity `vy` is sliding down the
// side of a `minecraft:honey_block` at `(bx, by, bz)` (`HoneyBlock.isSlidingDown`).
func IsEntitySlidingDownHoneyBlock(bx, by, bz int, ex, ey, ez, bbHalfWidth, vy float64, onGround bool) bool {
	if onGround {
		return false
	}
	if ey > float64(by)+0.9375-1e-7 {
		return false
	}
	if vy >= -0.08 {
		return false
	}
	dx := math.Abs(float64(bx) + 0.5 - ex)
	dz := math.Abs(float64(bz) + 0.5 - ez)
	overlap := 0.4375 + bbHalfWidth
	return dx+1e-7 > overlap || dz+1e-7 > overlap
}

// ApplyHoneyBlockSlideVelocity clamps an entity's downward velocity when
// sliding down a `minecraft:honey_block`, matching vanilla `HoneyBlock.doSlideMovement`:
// when `vy < -0.13`, horizontal velocity `(vx, vz)` is scaled by `-0.05 / vy`
// and `vy` is clamped to `-0.05`.
func ApplyHoneyBlockSlideVelocity(vx, vy, vz float64) (nx, ny, nz float64, throttled bool) {
	if vy < -0.13 {
		scale := HoneyBlockMaxSlideDownYDelta / vy
		return vx * scale, HoneyBlockMaxSlideDownYDelta, vz * scale, true
	}
	return vx, HoneyBlockMaxSlideDownYDelta, vz, false
}
