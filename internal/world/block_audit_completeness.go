package world

import (
	"math/rand"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// 5. Placement & Survival Rules (`CanBlockSurviveAt` / `CanPlaceBlockAt`)
// ---------------------------------------------------------------------------

// CanBlockSurviveAt reports whether `state` can survive at world coordinates
// `(x, y, z)` on `c` (`BlockState.canSurvive`).
func (c *Cache) CanBlockSurviveAt(x, y, z int, state uint16) bool {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false
	}
	_, stays := c.evaluateBlockSurvival(x, y, z, state)
	return stays
}

// CanPlaceBlockAt reports whether `state` can be placed at `(x, y, z)` on `c`,
// checking:
//   - `(x, y, z)` is within vertical world bounds `[MinY, MinY+WorldHeight)`.
//   - The existing block at `(x, y, z)` is replaceable (`IsReplaceableBlock`)
//     or combinable in-place (slab doubling, candle/sea_pickle/turtle_egg/snow
//     stacking, multiface growth merging).
//   - For double-height blocks (`half="lower"` doors/tall plants), `(x, y+1, z)`
//     is also within bounds and replaceable.
//   - `c.CanBlockSurviveAt(x, y, z, state)` is true.
func (c *Cache) CanPlaceBlockAt(x, y, z int, state uint16) bool {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false
	}
	existing := c.GetBlock(x, y, z)
	if !IsReplaceableBlock(existing) && !canCombineBlockInPlace(existing, state) {
		return false
	}
	info, ok := stateByID(state)
	if !ok || info.Name == "" {
		return false
	}
	if isDoubleHeightBlock(info.Name) && info.Properties["half"] == "lower" {
		if y+1 >= c.maxY() || !IsReplaceableBlock(c.GetBlock(x, y+1, z)) {
			return false
		}
	}
	return c.CanBlockSurviveAt(x, y, z, state)
}

func canCombineBlockInPlace(existing, placing uint16) bool {
	eInfo, ok1 := stateByID(existing)
	pInfo, ok2 := stateByID(placing)
	if !ok1 || !ok2 || eInfo.Name != pInfo.Name {
		return false
	}
	name := eInfo.Name
	if strings.HasSuffix(name, "_slab") {
		return eInfo.Properties["type"] == "bottom" || eInfo.Properties["type"] == "top"
	}
	if IsCandleBlockName(name) {
		cnt, _ := strconv.Atoi(eInfo.Properties["candles"])
		return cnt >= 1 && cnt < 4
	}
	if name == "minecraft:sea_pickle" {
		cnt, _ := strconv.Atoi(eInfo.Properties["pickles"])
		return cnt >= 1 && cnt < 4
	}
	if name == "minecraft:turtle_egg" {
		cnt, _ := strconv.Atoi(eInfo.Properties["eggs"])
		return cnt >= 1 && cnt < 4
	}
	if name == "minecraft:snow" {
		layers, _ := strconv.Atoi(eInfo.Properties["layers"])
		return layers >= 1 && layers < 8
	}
	if name == "minecraft:pink_petals" || name == "minecraft:wildflowers" || name == "minecraft:leaf_litter" {
		amt, _ := strconv.Atoi(eInfo.Properties["flower_amount"])
		if amt == 0 {
			amt, _ = strconv.Atoi(eInfo.Properties["segment_amount"])
		}
		return amt >= 1 && amt < 4
	}
	return IsMultifaceGrowthBlock(existing)
}

// ---------------------------------------------------------------------------
// 6. Tool & Item Block Interactions (Shovel, Axe, Hoe, Shears, Flint, Bottle, Bucket, BoneMeal)
// ---------------------------------------------------------------------------

// IsShovelItemID reports whether itemID is a shovel (`*_shovel`).
func IsShovelItemID(itemID string) bool {
	return ParseToolItem(itemID).Category == ToolShovel
}

// IsAxeItemID reports whether itemID is an axe (`*_axe`).
func IsAxeItemID(itemID string) bool {
	return ParseToolItem(itemID).Category == ToolAxe
}

// IsHoeItemID reports whether itemID is a hoe (`*_hoe`).
func IsHoeItemID(itemID string) bool {
	return ParseToolItem(itemID).Category == ToolHoe
}

// CanFlattenWithShovel reports whether `state` is in Vanilla 26.1.2
// `ShovelItem.FLATTENABLES` (`grass_block`, `dirt`, `podzol`, `coarse_dirt`,
// `mycelium`, `rooted_dirt` -> `minecraft:dirt_path`).
func CanFlattenWithShovel(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:grass_block", "minecraft:dirt", "minecraft:podzol",
		"minecraft:coarse_dirt", "minecraft:mycelium", "minecraft:rooted_dirt":
		return true
	default:
		return false
	}
}

// FlattenBlockWithShovelAt applies Vanilla 26.1.2 `ShovelItem.useOn` at `(x, y, z)`:
//   - If `clickedFace != "down"` and the block at `(x, y, z)` is in `FLATTENABLES`
//     and `(x, y+1, z)` is air, converts it to `minecraft:dirt_path`.
//   - If the block at `(x, y, z)` is a lit `campfire` or `soul_campfire`,
//     extinguishes it (`lit="false"`, `dousedCampfire = true`).
func (c *Cache) FlattenBlockWithShovelAt(x, y, z int, clickedFace string) (changed bool, dousedCampfire bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, false, res
	}
	cur := c.GetBlock(x, y, z)
	info, ok := stateByID(cur)
	if !ok {
		return false, false, res
	}
	if (info.Name == "minecraft:campfire" || info.Name == "minecraft:soul_campfire") && info.Properties["lit"] == "true" {
		if unlit, ok := withStateProperty(cur, "lit", "false"); ok {
			applied, upd := c.ApplyBlockWithUpdates(x, y, z, unlit)
			return applied, applied, upd
		}
		return false, false, res
	}
	if strings.EqualFold(strings.TrimSpace(clickedFace), "down") {
		return false, false, res
	}
	if !CanFlattenWithShovel(cur) {
		return false, false, res
	}
	if y+1 < c.maxY() && !isAirState(c.GetBlock(x, y+1, z)) {
		return false, false, res
	}
	dirtPath, ok := nameToStateID("minecraft:dirt_path", nil)
	if !ok {
		return false, false, res
	}
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, dirtPath)
	return applied, false, upd
}

var strippableLogsAndWoods = map[string]string{
	"minecraft:oak_log":        "minecraft:stripped_oak_log",
	"minecraft:oak_wood":       "minecraft:stripped_oak_wood",
	"minecraft:dark_oak_log":   "minecraft:stripped_dark_oak_log",
	"minecraft:dark_oak_wood":  "minecraft:stripped_dark_oak_wood",
	"minecraft:pale_oak_log":   "minecraft:stripped_pale_oak_log",
	"minecraft:pale_oak_wood":  "minecraft:stripped_pale_oak_wood",
	"minecraft:acacia_log":     "minecraft:stripped_acacia_log",
	"minecraft:acacia_wood":    "minecraft:stripped_acacia_wood",
	"minecraft:cherry_log":     "minecraft:stripped_cherry_log",
	"minecraft:cherry_wood":    "minecraft:stripped_cherry_wood",
	"minecraft:birch_log":      "minecraft:stripped_birch_log",
	"minecraft:birch_wood":     "minecraft:stripped_birch_wood",
	"minecraft:jungle_log":     "minecraft:stripped_jungle_log",
	"minecraft:jungle_wood":    "minecraft:stripped_jungle_wood",
	"minecraft:spruce_log":     "minecraft:stripped_spruce_log",
	"minecraft:spruce_wood":    "minecraft:stripped_spruce_wood",
	"minecraft:mangrove_log":   "minecraft:stripped_mangrove_log",
	"minecraft:mangrove_wood":  "minecraft:stripped_mangrove_wood",
	"minecraft:crimson_stem":   "minecraft:stripped_crimson_stem",
	"minecraft:crimson_hyphae": "minecraft:stripped_crimson_hyphae",
	"minecraft:warped_stem":    "minecraft:stripped_warped_stem",
	"minecraft:warped_hyphae":  "minecraft:stripped_warped_hyphae",
	"minecraft:bamboo_block":   "minecraft:stripped_bamboo_block",
}

// StrippedBlockState returns the stripped log/wood/stem/hyphae/bamboo_block
// state for `state` (preserving `axis`), matching Vanilla 26.1.2 `AxeItem.STRIPPABLES`.
func StrippedBlockState(state uint16) (uint16, bool) {
	info, ok := stateByID(state)
	if !ok {
		return state, false
	}
	strippedName, ok := strippableLogsAndWoods[info.Name]
	if !ok {
		return state, false
	}
	axis := info.Properties["axis"]
	if axis == "" {
		axis = "y"
	}
	st, ok := nameToStateID(strippedName, map[string]string{"axis": axis})
	if !ok {
		return state, false
	}
	return st, true
}

// UseAxeOnBlockAt applies Vanilla 26.1.2 `AxeItem.useOn` at `(x, y, z)`:
//   - Strips logs, woods, stems, hyphae, or `bamboo_block` (`action = "strip"`).
//   - Scrapes one oxidation stage off unwaxed copper (`action = "scrape"`).
//   - Removes wax from waxed copper (`action = "unwax"`).
func (c *Cache) UseAxeOnBlockAt(x, y, z int) (action string, newState uint16, ok bool, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return "", StateAir, false, res
	}
	cur := c.GetBlock(x, y, z)
	if stripped, canStrip := StrippedBlockState(cur); canStrip {
		applied, upd := c.ApplyBlockWithUpdates(x, y, z, stripped)
		if applied {
			return "strip", stripped, true, upd
		}
		return "", cur, false, upd
	}
	nextSt, copperAction, upd, changed := c.UseAxeOnCopperAt(x, y, z)
	if changed {
		switch copperAction {
		case CopperAxeActionUnwax:
			return "unwax", nextSt, true, upd
		case CopperAxeActionScrape:
			return "scrape", nextSt, true, upd
		default:
			return "copper", nextSt, true, upd
		}
	}
	return "", cur, false, res
}

// TillSoilWithDropsAt applies Vanilla 26.1.2 `HoeItem.useOn` at `(x, y, z)`,
// returning any dropped items (specifically `1x minecraft:hanging_roots` when
// tilling `minecraft:rooted_dirt` into `minecraft:dirt`).
func (c *Cache) TillSoilWithDropsAt(x, y, z int) (tilled bool, drops []ItemStack, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, nil, res
	}
	before := c.GetBlock(x, y, z)
	tilled, res = c.TillSoilAt(x, y, z)
	if !tilled {
		return false, nil, res
	}
	if isBlockNamed(before, "minecraft:rooted_dirt") {
		drops = []ItemStack{NewNamedItemStack("minecraft:hanging_roots", 1)}
	}
	return true, drops, res
}

// CarvePumpkinWithShearsAt carves an uncarved `minecraft:pumpkin` at `(x, y, z)`
// into `minecraft:carved_pumpkin[facing=carveFacing]` and returns the vanilla
// `4x minecraft:pumpkin_seeds` drop.
func (c *Cache) CarvePumpkinWithShearsAt(x, y, z int, carveFacing string) (carved bool, drops []ItemStack, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, nil, res
	}
	cur := c.GetBlock(x, y, z)
	if !isBlockNamed(cur, "minecraft:pumpkin") {
		return false, nil, res
	}
	facing := strings.ToLower(strings.TrimSpace(carveFacing))
	switch facing {
	case "north", "south", "west", "east":
	default:
		facing = "north"
	}
	carvedSt, ok := nameToStateID("minecraft:carved_pumpkin", map[string]string{"facing": facing})
	if !ok {
		return false, nil, res
	}
	applied, upd := c.ApplyBlockWithUpdates(x, y, z, carvedSt)
	if !applied {
		return false, nil, upd
	}
	return true, []ItemStack{NewNamedItemStack("minecraft:pumpkin_seeds", 4)}, upd
}

// InteractBlockWithItemAt provides a unified world-level entry point for
// item-on-block right-click interactions in Vanilla 26.1.2:
//   - Shovel (`*_shovel`): flattens dirt/grass/podzol/coarse_dirt/mycelium/rooted_dirt -> `dirt_path` or douses lit campfire.
//   - Axe (`*_axe`): strips logs/stems/woods/bamboo_block, scrapes oxidized copper, or unwaxes waxed copper.
//   - Hoe (`*_hoe`): tills soil -> `farmland` or `coarse_dirt`/`rooted_dirt` -> `dirt` (+ `hanging_roots` drop).
//   - Shears (`minecraft:shears`): carves `pumpkin` -> `carved_pumpkin` (+ `4x pumpkin_seeds`), shears growing plant tip (`kelp`, `cave_vines`, `weeping_vines`, `twisting_vines`) to `age=25`, or harvests `3x honeycomb` from full `beehive`/`bee_nest`.
//   - Honeycomb (`minecraft:honeycomb`): waxes unwaxed copper block.
//   - Flint and steel / Fire charge (`minecraft:flint_and_steel`, `minecraft:fire_charge`): lights unlit campfire, candle, candle_cake, or ignites fire/portal on adjacent block.
//   - Water bottle (`minecraft:potion`): converts `dirt`/`coarse_dirt`/`rooted_dirt` -> `minecraft:mud` (returning `replacementItem = "minecraft:glass_bottle"`).
//   - Glass bottle (`minecraft:glass_bottle`): harvests `minecraft:honey_bottle` from full `beehive`/`bee_nest`.
//   - Buckets (`water_bucket`, `lava_bucket`, `bucket`): places or picks up fluid / waterlogs block.
//   - Bone meal (`minecraft:bone_meal`): fertilizes crops, saplings, moss, azalea, propagandules, etc.
func (c *Cache) InteractBlockWithItemAt(
	x, y, z int,
	clickedFace string,
	itemID string,
	rng *rand.Rand,
) (handled bool, action string, replacementItem string, drops []ItemStack, res BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false, "", "", nil, res
	}
	normItem := normalizeResourceID(itemID)
	spec := ParseToolItem(normItem)

	switch spec.Category {
	case ToolShovel:
		changed, doused, upd := c.FlattenBlockWithShovelAt(x, y, z, clickedFace)
		if changed {
			if doused {
				return true, "douse_campfire", "", nil, upd
			}
			return true, "flatten", "", nil, upd
		}
	case ToolAxe:
		act, _, ok, upd := c.UseAxeOnBlockAt(x, y, z)
		if ok {
			return true, act, "", nil, upd
		}
	case ToolHoe:
		tilled, tillDrops, upd := c.TillSoilWithDropsAt(x, y, z)
		if tilled {
			return true, "till", "", tillDrops, upd
		}
	case ToolShears:
		if carved, seedDrops, upd := c.CarvePumpkinWithShearsAt(x, y, z, clickedFace); carved {
			return true, "carve_pumpkin", "", seedDrops, upd
		}
		if _, upd, sheared := c.ShearGrowingPlantTipAt(x, y, z); sheared {
			return true, "shear_plant_tip", "", nil, upd
		}
		cur := c.GetBlock(x, y, z)
		if info, ok := stateByID(cur); ok && (info.Name == "minecraft:beehive" || info.Name == "minecraft:bee_nest") && info.Properties["honey_level"] == "5" {
			if resetSt, ok := withStateProperty(cur, "honey_level", "0"); ok {
				_, upd := c.ApplyBlockWithUpdates(x, y, z, resetSt)
				return true, "shear_beehive", "", []ItemStack{NewNamedItemStack("minecraft:honeycomb", 3)}, upd
			}
		}
	}

	switch normItem {
	case "minecraft:honeycomb":
		if _, upd, waxed := c.WaxCopperAt(x, y, z); waxed {
			return true, "wax_on", "", nil, upd
		}
	case "minecraft:potion", "minecraft:water_bottle":
		if ok, upd := c.ConvertDirtToMudAt(x, y, z); ok {
			return true, "convert_mud", "minecraft:glass_bottle", nil, upd
		}
	case "minecraft:glass_bottle":
		cur := c.GetBlock(x, y, z)
		if info, ok := stateByID(cur); ok && (info.Name == "minecraft:beehive" || info.Name == "minecraft:bee_nest") && info.Properties["honey_level"] == "5" {
			if resetSt, ok := withStateProperty(cur, "honey_level", "0"); ok {
				_, upd := c.ApplyBlockWithUpdates(x, y, z, resetSt)
				return true, "bottle_honey", "minecraft:honey_bottle", nil, upd
			}
		}
	case "minecraft:flint_and_steel", "minecraft:fire_charge":
		cur := c.GetBlock(x, y, z)
		if info, ok := stateByID(cur); ok {
			if (info.Name == "minecraft:campfire" || info.Name == "minecraft:soul_campfire") && info.Properties["lit"] == "false" && info.Properties["waterlogged"] != "true" {
				if litSt, ok := withStateProperty(cur, "lit", "true"); ok {
					_, upd := c.ApplyBlockWithUpdates(x, y, z, litSt)
					return true, "ignite_campfire", "", nil, upd
				}
			}
			if (IsCandleBlockName(info.Name) || IsCandleCakeBlockName(info.Name)) && info.Properties["lit"] == "false" && info.Properties["waterlogged"] != "true" {
				if litSt, ok := withStateProperty(cur, "lit", "true"); ok {
					_, upd := c.ApplyBlockWithUpdates(x, y, z, litSt)
					return true, "ignite_candle", "", nil, upd
				}
			}
		}
	case "minecraft:water_bucket":
		if placed, _, upd := c.PlaceFluidAt(x, y, z, FluidWater); placed {
			return true, "empty_water_bucket", "minecraft:bucket", nil, upd
		}
	case "minecraft:lava_bucket":
		if placed, _, upd := c.PlaceFluidAt(x, y, z, FluidLava); placed {
			return true, "empty_lava_bucket", "minecraft:bucket", nil, upd
		}
	case "minecraft:bucket":
		if filledBucket, ok, upd := c.PickupFluidAt(x, y, z); ok {
			return true, "fill_bucket", filledBucket, nil, upd
		}
	case "minecraft:bone_meal":
		before := c.GetBlock(x, y, z)
		if consumed, upd := c.ApplyBoneMeal(x, y, z, rng); consumed {
			return true, "bone_meal", "", BoneMealDropsForBlock(before), upd
		}
	}

	return false, "", "", nil, res
}
