package world

import (
	"math/rand"
	"strconv"
	"strings"
)

// EvaluateBlockDrops computes the vanilla 26.1.2 survival item drops for
// breaking `state` with `toolItemID`, `hasSilkTouch`, and `fortuneLevel`.
func EvaluateBlockDrops(
	state uint16,
	toolItemID string,
	hasSilkTouch bool,
	fortuneLevel int,
	rng *rand.Rand,
) []ItemStack {
	if state == StateAir || state == StateWater || state == StateLava || state == StateBedrock {
		return nil
	}
	info, ok := stateByID(state)
	if !ok || info.Name == "" {
		return nil
	}
	name := info.Name
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if fortuneLevel < 0 {
		fortuneLevel = 0
	}

	// 1. Blocks that NEVER drop anything in survival (even with Silk Touch):
	switch name {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air",
		"minecraft:water", "minecraft:lava", "minecraft:bubble_column",
		"minecraft:bedrock", "minecraft:barrier", "minecraft:light",
		"minecraft:end_portal_frame", "minecraft:end_portal", "minecraft:end_gateway",
		"minecraft:nether_portal", "minecraft:fire", "minecraft:soul_fire",
		"minecraft:spawner", "minecraft:trial_spawner", "minecraft:vault",
		"minecraft:budding_amethyst", "minecraft:reinforced_deepslate",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel",
		"minecraft:frogspawn", "minecraft:moving_piston", "minecraft:piston_head":
		return nil
	}
	if IsInfestedBlock(state) {
		return nil
	}

	// Upper half of doors / tall plants or head part of beds drops nothing directly (base half drops the item).
	if info.Properties["half"] == "upper" && (strings.HasSuffix(name, "_door") || isDoubleHeightPlantName(name)) {
		return nil
	}
	if info.Properties["part"] == "head" && strings.HasSuffix(name, "_bed") {
		return nil
	}

	spec := ParseToolItem(toolItemID)
	isShears := spec.Category == ToolShears
	isPickaxe := spec.Category == ToolPickaxe

	// 2. Check tool requirement (`RequiresCorrectToolForDrops`):
	if RequiresCorrectToolForDrops(state) {
		// Special case: cobweb with Silk Touch or Shears/Sword, snow with Silk Touch or Shovel.
		if name == "minecraft:cobweb" {
			if hasSilkTouch || isShears {
				return []ItemStack{NewNamedItemStack("minecraft:cobweb", 1)}
			}
			if spec.Category == ToolSword {
				return []ItemStack{NewNamedItemStack("minecraft:string", 1)}
			}
			return nil
		}
		if name == "minecraft:snow" || name == "minecraft:snow_block" {
			if !hasSilkTouch && spec.Category != ToolShovel {
				return nil
			}
		} else if !CanHarvestBlockWithTool(state, toolItemID) {
			return nil
		}
	}

	// 3. Amethyst buds & clusters:
	if IsAmethystBudOrClusterName(name) {
		return AmethystClusterDrops(state, hasSilkTouch, isPickaxe, fortuneLevel, rng)
	}

	// 4. Coral blocks, corals, and coral fans:
	if strings.HasSuffix(name, "_coral_block") {
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		if deadSt, isLive := DeadCoralCounterpart(state); isLive {
			return []ItemStack{NewNamedItemStack(BlockName(deadSt), 1)}
		}
		return []ItemStack{NewNamedItemStack(name, 1)}
	}
	if IsCoralPlantOrFloorFanName(name) || strings.HasSuffix(name, "_coral_wall_fan") {
		if !hasSilkTouch {
			return nil
		}
		itemName := strings.Replace(name, "_coral_wall_fan", "_coral_fan", 1)
		return []ItemStack{NewNamedItemStack(itemName, 1)}
	}

	// 5. Multiface blocks (`vine`, `glow_lichen`, `sculk_vein`, `resin_clump`):
	switch name {
	case "minecraft:vine", "minecraft:glow_lichen", "minecraft:sculk_vein", "minecraft:resin_clump":
		return MultifaceBreakDrops(state, toolItemID, hasSilkTouch)
	}

	// 6. Turtle Egg:
	if name == "minecraft:turtle_egg" {
		return TurtleEggBreakDrops(state, hasSilkTouch)
	}

	// 7. Chorus Plant & Chorus Flower:
	if name == "minecraft:chorus_flower" || name == "minecraft:chorus_plant" {
		return ChorusBlockDrops(state, true, rng)
	}

	// 8. Ores (require correct pickaxe tier, already verified above):
	switch name {
	case "minecraft:coal_ore", "minecraft:deepslate_coal_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:coal", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:iron_ore", "minecraft:deepslate_iron_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:raw_iron", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:gold_ore", "minecraft:deepslate_gold_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:raw_gold", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:diamond_ore", "minecraft:deepslate_diamond_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:diamond", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:emerald_ore", "minecraft:deepslate_emerald_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:emerald", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:nether_quartz_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:quartz", int32(OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:copper_ore", "minecraft:deepslate_copper_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		base := 2 + rng.Intn(4) // 2..5
		return []ItemStack{NewNamedItemStack("minecraft:raw_copper", int32(base*OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:lapis_ore", "minecraft:deepslate_lapis_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		base := 4 + rng.Intn(6) // 4..9
		return []ItemStack{NewNamedItemStack("minecraft:lapis_lazuli", int32(base*OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:nether_gold_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		base := 2 + rng.Intn(5) // 2..6
		return []ItemStack{NewNamedItemStack("minecraft:gold_nugget", int32(base*OreDropsMultiplier(fortuneLevel, rng)))}

	case "minecraft:redstone_ore", "minecraft:deepslate_redstone_ore":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		cnt := 4 + rng.Intn(2) // 4..5
		if fortuneLevel > 0 {
			cnt += rng.Intn(fortuneLevel + 1)
		}
		return []ItemStack{NewNamedItemStack("minecraft:redstone", int32(cnt))}
	}

	// 9. Stone / Deepslate / Turf / Nylium / Dirt conversions:
	switch name {
	case "minecraft:stone":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:stone", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:cobblestone", 1)}

	case "minecraft:deepslate":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:deepslate", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:cobbled_deepslate", 1)}

	case "minecraft:grass_block", "minecraft:mycelium", "minecraft:podzol":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:dirt", 1)}

	case "minecraft:dirt_path", "minecraft:farmland":
		// In vanilla 26.1.2, dirt_path and farmland ALWAYS drop dirt (even with Silk Touch).
		return []ItemStack{NewNamedItemStack("minecraft:dirt", 1)}

	case "minecraft:crimson_nylium", "minecraft:warped_nylium":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:netherrack", 1)}

	case "minecraft:clay":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:clay", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:clay_ball", 4)}

	case "minecraft:snow_block":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:snow_block", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:snowball", 4)}

	case "minecraft:snow":
		layers, err := strconv.Atoi(info.Properties["layers"])
		if err != nil || layers < 1 {
			layers = 1
		}
		if hasSilkTouch {
			if layers >= 8 {
				return []ItemStack{NewNamedItemStack("minecraft:snow_block", 1)}
			}
			return []ItemStack{NewNamedItemStack("minecraft:snow", int32(layers))}
		}
		return []ItemStack{NewNamedItemStack("minecraft:snowball", int32(layers))}

	case "minecraft:gravel":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:gravel", 1)}
		}
		if rollFortuneFlintOrGildedChance(fortuneLevel, rng) {
			return []ItemStack{NewNamedItemStack("minecraft:flint", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:gravel", 1)}

	case "minecraft:gilded_blackstone":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:gilded_blackstone", 1)}
		}
		if rollFortuneFlintOrGildedChance(fortuneLevel, rng) {
			return []ItemStack{NewNamedItemStack("minecraft:gold_nugget", int32(2+rng.Intn(4)))}
		}
		return []ItemStack{NewNamedItemStack("minecraft:gilded_blackstone", 1)}

	case "minecraft:glowstone":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:glowstone", 1)}
		}
		cnt := 2 + rng.Intn(3) // 2..4
		if fortuneLevel > 0 {
			cnt += rng.Intn(fortuneLevel + 1)
		}
		if cnt > 4 {
			cnt = 4
		}
		return []ItemStack{NewNamedItemStack("minecraft:glowstone_dust", int32(cnt))}

	case "minecraft:sea_lantern":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:sea_lantern", 1)}
		}
		cnt := 2 + rng.Intn(2) // 2..3
		if fortuneLevel > 0 {
			cnt += rng.Intn(fortuneLevel + 1)
		}
		if cnt > 5 {
			cnt = 5
		}
		return []ItemStack{NewNamedItemStack("minecraft:prismarine_crystals", int32(cnt))}

	case "minecraft:melon":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:melon", 1)}
		}
		cnt := 3 + rng.Intn(5) // 3..7
		if fortuneLevel > 0 {
			cnt += rng.Intn(fortuneLevel + 1)
		}
		if cnt > 9 {
			cnt = 9
		}
		return []ItemStack{NewNamedItemStack("minecraft:melon_slice", int32(cnt))}

	case "minecraft:bookshelf":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:bookshelf", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:book", 3)}

	case "minecraft:chiseled_bookshelf":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:chiseled_bookshelf", 1)}
		}
		return nil

	case "minecraft:ender_chest":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:ender_chest", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:obsidian", 8)}

	case "minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron":
		return []ItemStack{NewNamedItemStack("minecraft:cauldron", 1)}

	case "minecraft:campfire":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:campfire", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:charcoal", 2)}

	case "minecraft:soul_campfire":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:soul_campfire", 1)}
		}
		return []ItemStack{NewNamedItemStack("minecraft:soul_soil", 1)}

	case "minecraft:beehive":
		return []ItemStack{NewNamedItemStack("minecraft:beehive", 1)}

	case "minecraft:bee_nest":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack("minecraft:bee_nest", 1)}
		}
		return nil

	case "minecraft:tinted_glass":
		// Tinted glass always drops itself even without Silk Touch!
		return []ItemStack{NewNamedItemStack("minecraft:tinted_glass", 1)}

	case "minecraft:glass", "minecraft:glass_pane",
		"minecraft:ice", "minecraft:packed_ice", "minecraft:blue_ice",
		"minecraft:sculk", "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:sculk_catalyst", "minecraft:sculk_shrieker":
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return nil

	case "minecraft:frosted_ice", "minecraft:cake":
		return nil

	case "minecraft:twisting_vines", "minecraft:twisting_vines_plant":
		if hasSilkTouch || isShears || rollVineFortuneChance(fortuneLevel, rng) {
			return []ItemStack{NewNamedItemStack("minecraft:twisting_vines", 1)}
		}
		return nil

	case "minecraft:weeping_vines", "minecraft:weeping_vines_plant":
		if hasSilkTouch || isShears || rollVineFortuneChance(fortuneLevel, rng) {
			return []ItemStack{NewNamedItemStack("minecraft:weeping_vines", 1)}
		}
		return nil

	case "minecraft:short_grass", "minecraft:fern", "minecraft:tall_grass", "minecraft:large_fern":
		if isShears {
			baseItem := name
			if name == "minecraft:tall_grass" {
				baseItem = "minecraft:short_grass"
			} else if name == "minecraft:large_fern" {
				baseItem = "minecraft:fern"
			}
			cnt := int32(1)
			if name == "minecraft:tall_grass" || name == "minecraft:large_fern" {
				cnt = 2
			}
			return []ItemStack{NewNamedItemStack(baseItem, cnt)}
		}
		if rng.Intn(8) == 0 {
			cnt := 1
			if fortuneLevel > 0 {
				cnt += rng.Intn(fortuneLevel*2 + 1)
			}
			return []ItemStack{NewNamedItemStack("minecraft:wheat_seeds", int32(cnt))}
		}
		return nil

	case "minecraft:dead_bush":
		if isShears {
			return []ItemStack{NewNamedItemStack("minecraft:dead_bush", 1)}
		}
		sticks := rng.Intn(3) // 0..2
		if sticks > 0 {
			return []ItemStack{NewNamedItemStack("minecraft:stick", int32(sticks))}
		}
		return nil

	case "minecraft:seagrass", "minecraft:tall_seagrass":
		if isShears {
			return []ItemStack{NewNamedItemStack("minecraft:seagrass", 1)}
		}
		return nil

	case "minecraft:hanging_roots", "minecraft:nether_sprouts", "minecraft:pale_hanging_moss",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush":
		if isShears {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return nil
	}

	if strings.HasSuffix(name, "_stained_glass") || strings.HasSuffix(name, "_stained_glass_pane") {
		if hasSilkTouch {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return nil
	}

	if strings.HasSuffix(name, "_leaves") {
		if hasSilkTouch || isShears {
			return []ItemStack{NewNamedItemStack(name, 1)}
		}
		return LeafDecayDrops(state, fortuneLevel, rng)
	}

	// Crops (`wheat`, `carrots`, `potatoes`, `beetroots`, `nether_wart`, `cocoa`, `sweet_berry_bush`, `torchflower_crop`, `pitcher_crop`, stems):
	switch name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:nether_wart", "minecraft:cocoa", "minecraft:sweet_berry_bush",
		"minecraft:torchflower_crop", "minecraft:pitcher_crop":
		return CropDropsForBlock(state, fortuneLevel, rng)
	}

	// Double slabs drop 2 slabs:
	if strings.HasSuffix(name, "_slab") && info.Properties["type"] == "double" {
		return []ItemStack{NewNamedItemStack(name, 2)}
	}

	// Potted plants drop 1 flower_pot + 1 plant item:
	if plantItem, isPotted := ItemForPottedBlock(state); isPotted {
		return []ItemStack{
			NewNamedItemStack("minecraft:flower_pot", 1),
			NewNamedItemStack(plantItem, 1),
		}
	}

	// Wall skulls/heads drop their standing skull/head item:
	if skullItem, isSkull := SkullItemForBlock(state); isSkull {
		return []ItemStack{NewNamedItemStack(skullItem, 1)}
	}

	// Multi-count stackable blocks (`candles`, `sea_pickle`, `pink_petals`, `wildflowers`, `leaf_litter`):
	if strings.HasSuffix(name, "_candle") || name == "minecraft:candle" {
		cnt, err := strconv.Atoi(info.Properties["candles"])
		if err != nil || cnt < 1 {
			cnt = 1
		}
		return []ItemStack{NewNamedItemStack(name, int32(cnt))}
	}
	if name == "minecraft:sea_pickle" {
		cnt, err := strconv.Atoi(info.Properties["pickles"])
		if err != nil || cnt < 1 {
			cnt = 1
		}
		return []ItemStack{NewNamedItemStack("minecraft:sea_pickle", int32(cnt))}
	}
	if name == "minecraft:pink_petals" || name == "minecraft:wildflowers" || name == "minecraft:leaf_litter" {
		cnt, err := strconv.Atoi(info.Properties["flower_amount"])
		if err != nil || cnt < 1 {
			if seg, err2 := strconv.Atoi(info.Properties["segment_amount"]); err2 == nil && seg >= 1 {
				cnt = seg
			} else {
				cnt = 1
			}
		}
		return []ItemStack{NewNamedItemStack(name, int32(cnt))}
	}

	// Default block drop via BlockDropItem (or named item stack for blocks without a legacy numeric item ID):
	if drop, ok := BlockDropItem(state); ok && !drop.IsEmpty() {
		return []ItemStack{drop}
	}
	return []ItemStack{NewNamedItemStack(name, 1)}
}

func rollFortuneFlintOrGildedChance(fortuneLevel int, rng *rand.Rand) bool {
	switch {
	case fortuneLevel <= 0:
		return rng.Intn(10) == 0 // 10%
	case fortuneLevel == 1:
		return rng.Intn(7) == 0 // ~14.28%
	case fortuneLevel == 2:
		return rng.Intn(4) == 0 // 25%
	default:
		return true // 100% at Fortune III+
	}
}

func rollVineFortuneChance(fortuneLevel int, rng *rand.Rand) bool {
	switch {
	case fortuneLevel <= 0:
		return rng.Float64() < 0.33
	case fortuneLevel == 1:
		return rng.Float64() < 0.55
	case fortuneLevel == 2:
		return rng.Float64() < 0.77
	default:
		return true
	}
}

func isDoubleHeightPlantName(name string) bool {
	switch name {
	case "minecraft:tall_grass", "minecraft:large_fern", "minecraft:tall_seagrass",
		"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
		"minecraft:pitcher_plant", "minecraft:pitcher_crop":
		return true
	default:
		return false
	}
}


// PlaceOrIncrementTurtleEggAt places a `minecraft:turtle_egg` (`eggs=1, hatch=0`)
// at (x, y, z) if air, or increments `eggs` (`1 -> 2 -> 3 -> 4`) if already a
// turtle egg with `eggs < 4`.
func (c *Cache) PlaceOrIncrementTurtleEggAt(x, y, z int) (newState uint16, res BlockUpdateResult, ok bool) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return StateAir, res, false
	}
	cur := c.GetBlock(x, y, z)
	if eggs, hatch, isEgg := TurtleEggCountAndHatch(cur); isEgg {
		if eggs >= TurtleEggMaxCount {
			return cur, res, false
		}
		target := TurtleEggState(eggs+1, hatch)
		applied, upd := c.ApplyBlockWithUpdates(x, y, z, target)
		return c.GetBlock(x, y, z), upd, applied
	}
	if !isAirState(cur) {
		return cur, res, false
	}
	target := TurtleEggState(1, 0)
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, target)
	return c.GetBlock(x, y, z), upd, applied
}

// TrampleTurtleEggAt decrements the `eggs` count of a `minecraft:turtle_egg` at
// (x, y, z) by 1 (`4 -> 3 -> 2 -> 1 -> StateAir`) when trampled by an entity or
// zombie, returning the remaining egg count (`0` when the block is destroyed).
func (c *Cache) TrampleTurtleEggAt(x, y, z int) (remainingEggs int, res BlockUpdateResult, trampled bool) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return 0, res, false
	}
	cur := c.GetBlock(x, y, z)
	eggs, hatch, isEgg := TurtleEggCountAndHatch(cur)
	if !isEgg {
		return 0, res, false
	}
	if eggs <= 1 {
		broken, upd := c.BreakBlockWithUpdates(x, y, z)
		return 0, upd, broken
	}
	nextState := TurtleEggState(eggs-1, hatch)
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, nextState)
	return eggs - 1, upd, applied
}

// IsTurtleEggHatchSand reports whether `state` is a valid sand substrate
// (`#minecraft:sand`: `minecraft:sand`, `minecraft:red_sand`, `minecraft:suspicious_sand`)
// on which `minecraft:turtle_egg` can incubate and hatch during random ticks.
func IsTurtleEggHatchSand(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:sand", "minecraft:red_sand", "minecraft:suspicious_sand":
		return true
	default:
		return false
	}
}

// ShouldTurtleEggCrackOnRandomTick implements vanilla `TurtleEggBlock.shouldUpdateHatchLevel`:
//   - During late night (`dayTime % 24000` in `[21600, 22550]`), always returns true!
//   - At all other times of day, returns true with probability `1 / 500`.
func ShouldTurtleEggCrackOnRandomTick(dayTime int64, rng *rand.Rand) bool {
	tod := dayTime % 24000
	if tod < 0 {
		tod += 24000
	}
	if tod >= 21600 && tod <= 22550 {
		return true
	}
	if rng == nil {
		return false
	}
	return rng.Intn(500) == 0
}

// RandomTickTurtleEggAt executes a single random tick on a `minecraft:turtle_egg`
// at (x, y, z) given `dayTime`:
//   - Requires `#minecraft:sand` at `(x, y-1, z)`.
//   - When `ShouldTurtleEggCrackOnRandomTick(dayTime, rng)` succeeds:
//   - If `hatch < 2`, increments `hatch` (`0 -> 1` or `1 -> 2`).
//   - If `hatch == 2`, breaks the block to air and returns `hatchedEggs = eggs` (`1..4`).
func (c *Cache) RandomTickTurtleEggAt(x, y, z int, dayTime int64, rng *rand.Rand) (newHatch int, hatchedEggs int, changed bool, res BlockUpdateResult) {
	if c == nil || y <= c.minY() || y >= c.maxY() {
		return 0, 0, false, res
	}
	cur := c.GetBlock(x, y, z)
	eggs, hatch, isEgg := TurtleEggCountAndHatch(cur)
	if !isEgg {
		return 0, 0, false, res
	}
	if !IsTurtleEggHatchSand(c.GetBlock(x, y-1, z)) {
		return hatch, 0, false, res
	}
	if !ShouldTurtleEggCrackOnRandomTick(dayTime, rng) {
		return hatch, 0, false, res
	}
	if hatch < TurtleEggMaxHatch {
		nextHatch := hatch + 1
		nextState := TurtleEggState(eggs, nextHatch)
		c.setBlockRecorded(x, y, z, nextState, &res)
		return nextHatch, 0, true, res
	}
	// Hatch stage 2 -> hatch all eggs!
	c.setBlockRecorded(x, y, z, StateAir, &res)
	c.runNeighborSupportPass(x, y, z, &res)
	c.scheduleAround(x, y, z)
	return TurtleEggMaxHatch, eggs, true, res
}

// TurtleEggBreakDrops returns the item drop when breaking a `minecraft:turtle_egg`
// block (`1x` or `eggs` count of `minecraft:turtle_egg` with Silk Touch, nil without).
func TurtleEggBreakDrops(state uint16, hasSilkTouch bool) []ItemStack {
	if !hasSilkTouch {
		return nil
	}
	eggs, _, ok := TurtleEggCountAndHatch(state)
	if !ok {
		return nil
	}
	return []ItemStack{NewNamedItemStack("minecraft:turtle_egg", int32(eggs))}
}
