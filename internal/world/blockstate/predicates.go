package blockstate

import "strings"

// Pure block-state classification predicates used by collision boxes, sound
// groups, and hardness calculations inside package blockstate.

// IsInstantBreakBlock reports whether state has zero hardness in survival mode
// (e.g. tall grass, flowers, saplings, torches), breaking immediately on
// START_DESTROY_BLOCK (status 0).
func IsInstantBreakBlock(state uint16) bool {
	st, ok := stateByID(state)
	if !ok || st.Name == "" {
		return false
	}
	if strings.HasPrefix(st.Name, "minecraft:potted_") || st.Name == "minecraft:flower_pot" {
		return true
	}
	for _, suffix := range []string{"_sapling", "_flower", "_tulip", "_mushroom", "_torch"} {
		if strings.HasSuffix(st.Name, suffix) {
			return true
		}
	}
	switch st.Name {
	case "minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern",
		"minecraft:large_fern", "minecraft:dead_bush", "minecraft:dandelion",
		"minecraft:poppy", "minecraft:allium", "minecraft:azure_bluet",
		"minecraft:oxeye_daisy", "minecraft:cornflower",
		"minecraft:lily_of_the_valley", "minecraft:sunflower", "minecraft:sugar_cane",
		"minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:nether_wart", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:bamboo_sapling", "minecraft:torch",
		"minecraft:fire", "minecraft:soul_fire":
		return true
	}
	return false
}

func IsFenceBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "_fence")
}

func IsWallBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "_wall")
}

func IsFenceGateBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "_fence_gate")
}

func IsStairsBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "_stairs")
}

func IsPaneOrBarsBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	n := info.Name
	return n == "minecraft:iron_bars" ||
		n == "minecraft:glass_pane" ||
		strings.HasSuffix(n, "_stained_glass_pane") ||
		strings.HasSuffix(n, "copper_bars")
}

func IsFlowerPotBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && (info.Name == "minecraft:flower_pot" || strings.HasPrefix(info.Name, "minecraft:potted_"))
}

func IsSkullOrHeadBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:skeleton_skull", "minecraft:skeleton_wall_skull",
		"minecraft:wither_skeleton_skull", "minecraft:wither_skeleton_wall_skull",
		"minecraft:player_head", "minecraft:player_wall_head",
		"minecraft:zombie_head", "minecraft:zombie_wall_head",
		"minecraft:creeper_head", "minecraft:creeper_wall_head",
		"minecraft:dragon_head", "minecraft:dragon_wall_head",
		"minecraft:piglin_head", "minecraft:piglin_wall_head":
		return true
	default:
		return false
	}
}

func IsAmethystBudOrClusterBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:small_amethyst_bud", "minecraft:medium_amethyst_bud",
		"minecraft:large_amethyst_bud", "minecraft:amethyst_cluster":
		return true
	default:
		return false
	}
}

func IsCandleBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && (info.Name == "minecraft:candle" || strings.HasSuffix(info.Name, "_candle"))
}

func IsCandleCakeBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && (info.Name == "minecraft:candle_cake" || strings.HasSuffix(info.Name, "_candle_cake"))
}

func IsCopperBulbBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "copper_bulb")
}

func IsCopperGrateBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "copper_grate")
}

func IsCopperChestBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "copper_chest")
}

func IsCopperGolemStatueBlock(state uint16) bool {
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "copper_golem_statue")
}

func IsChainBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return info.Name == "minecraft:chain" || info.Name == "minecraft:iron_chain" || strings.HasSuffix(info.Name, "copper_chain")
}

func IsLanternBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return info.Name == "minecraft:lantern" || info.Name == "minecraft:soul_lantern" || strings.HasSuffix(info.Name, "copper_lantern")
}

func isStandaloneFluidBlock(state uint16) (uint8, int, bool) {
	if state == StateWater {
		return 1, 0, true
	}
	if state == StateLava {
		return 2, 0, true
	}
	info, ok := stateByID(state)
	if !ok {
		return 0, 0, false
	}
	switch info.Name {
	case "minecraft:water":
		return 1, 0, true
	case "minecraft:lava":
		return 2, 0, true
	default:
		return 0, 0, false
	}
}
