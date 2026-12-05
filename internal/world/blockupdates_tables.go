// Flat [totalBlockStates] lookup tables, direction/flag/metadata definitions,
// property override lookup, and redstone/piston classification helpers for
// runtime block updates.

package world

import (
	"strings"
	"sync"
)

const (
	buDirWest  uint8 = 0 // -1,  0,  0
	buDirEast  uint8 = 1 // +1,  0,  0
	buDirDown  uint8 = 2 //  0, -1,  0
	buDirUp    uint8 = 3 //  0, +1,  0
	buDirNorth uint8 = 4 //  0,  0, -1
	buDirSouth uint8 = 5 //  0,  0, +1
	buDirNone  uint8 = 6
)

var buDirOffsets = [6][3]int{
	{-1, 0, 0},
	{1, 0, 0},
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
}

func buDirFromOffset(dx, dy, dz int) uint8 {
	switch {
	case dx == -1 && dy == 0 && dz == 0:
		return buDirWest
	case dx == 1 && dy == 0 && dz == 0:
		return buDirEast
	case dx == 0 && dy == -1 && dz == 0:
		return buDirDown
	case dx == 0 && dy == 1 && dz == 0:
		return buDirUp
	case dx == 0 && dy == 0 && dz == -1:
		return buDirNorth
	case dx == 0 && dy == 0 && dz == 1:
		return buDirSouth
	default:
		return buDirNone
	}
}

const (
	buFlagAir uint64 = 1 << iota
	buFlagConductiveSolid
	buFlagRedstoneComponent
	buFlagHasAnalogOutput
	buFlagSturdySupport
	buFlagSoilOrFarmland
	buFlagSugarCaneSoil
	buFlagSnowBlockOrLayer
	buFlagFallingBlock
	buFlagConcretePowder
	buFlagCanFluidReplaceNonFluid
	buFlagSponge
	buFlagWetSponge
	buFlagRedstoneWire
	buFlagObserver
	buFlagNoteBlock
	buFlagTNT
	buFlagCopperBulb
	buFlagBell
	buFlagFenceGate
	buFlagNeedsPlacementReaction
	buFlagScheduleCandidate
	buFlagHasPartnerBreak
	buFlagNeedsOldStateCleanup
	buFlagPostPlacementSpecial
	buFlagPistonDestroyOnPush
	buFlagCanPistonPush
	buFlagNetherPortal
	buFlagBubbleColumn
	buFlagTripwireOrHook
	buFlagHasRedstoneSupport
	buFlagPoweredOrLit
	buFlagLockedOrSubtract
	buFlagAnvil
	buFlagDispenserOrDropper
	buFlagTrappedChest
	buFlagBarrel
	buFlagEnderChest
	buFlagPairableChest
	buFlagProjectileButton
	buFlagMobOnlyPlate
	buFlagButton
	buFlagPressurePlate
	buFlagLightningRod
	buFlagWeightedPlate
	buFlagLiveCoral
	buFlagRemovableAquatic
	buFlagWaterReplacement
	buFlagUpperHalf
	buFlagDoor
	buFlagTrapdoor
	buFlagRepeater
	buFlagComparator
	buFlagRedstoneTorch
	buFlagRedstoneWallTorch
	buFlagPistonBase
	buFlagSugarCane
	buFlagCactus
	buFlagFrostedIce
	buFlagSandOrRedSand
	buFlagPointedDripstone
)

const buFlagReactiveNeighborMask = buFlagObserver | buFlagNoteBlock | buFlagTNT | buFlagCopperBulb | buFlagBell | buFlagFenceGate

const (
	buFluidKindMask   uint8 = 0x03
	buFluidLevelShift uint8 = 2
	buFluidLevelMask  uint8 = 0x0f
	buFluidStandalone uint8 = 0x40
	buFluidWaterlog   uint8 = 0x80
)

const (
	supportNone uint8 = iota
	supportNetherPortal
	supportPistonHead
	supportSnowy
	supportNoteBlock
	supportCampfire
	supportCandle
	supportSoulFire
	supportFire
	supportStairs
	supportFence
	supportPaneOrBars
	supportWall
	supportFenceGate
	supportBell
	supportVine
	supportGlowLichen
	supportSculkVein
	supportPaleHangingMoss
	supportAmethyst
	supportChorus
	supportPointedDripstone
	supportWallMounted
	supportCeiling
	supportCactus
	supportSugarCane
	supportKelp
	supportDoubleHeight
	supportPitcherCrop
	supportPlant
	supportCocoa
	supportFarmland
	supportFloor
)

const (
	mechNone uint8 = iota
	mechRedstoneTorch
	mechRepeater
	mechComparator
	mechDoor
	mechTrapdoor
	mechFenceGate
	mechRedstoneLamp
	mechNoteBlock
	mechDispenser
	mechCrafter
	mechCommandBlock
	mechStructureBlock
	mechHopper
	mechRail
	mechPiston
	mechSkull
)

const (
	rsSourceNone uint8 = iota
	rsSourceWeakOnly
	rsSourceDirOnly
	rsSourceAttached
	rsSourceTorch
	rsSourceWire
	rsSourceCalibSculk
	rsSourceComparator
	rsSourceJukebox
	rsSourceTrappedChest
)

const (
	rsTickNone uint8 = iota
	rsTickButton
	rsTickPressurePlate
	rsTickRedstoneLamp
	rsTickObserver
	rsTickTarget
	rsTickLightningRod
	rsTickTripwire
	rsTickTripwireHook
	rsTickPiston
	rsTickRepeater
	rsTickComparator
	rsTickRedstoneTorch
	rsTickDispenser
	rsTickCrafter
	rsTickCommandBlock
	rsTickComposter
	rsTickCauldron
	rsTickFarmland
	rsTickFrostedIce
	rsTickEyeblossom
)

const (
	wireConnNone uint8 = 0
	wireConnSide uint8 = 1
	wireConnUp   uint8 = 2
)

type buStateMeta struct {
	flags            uint64
	blockTypeID      uint16
	toggleState      uint16
	auxState         uint16
	fluidInfo        uint8
	supportKind      uint8
	supportDir       uint8
	mechKind         uint8
	rsSourceKind     uint8
	rsPower          uint8
	rsDir            uint8
	wireMasks        uint8 // bits 0..3: wireConnectMask (N,S,W,E); bits 4..7: wirePointMask (N,S,W,E)
	redstoneTickKind uint8
	extraByte        uint8 // repeater delay (1..4) or button delay (20/30)
}

var (
	buTableOnce           sync.Once
	buStateTable          [totalBlockStates]buStateMeta
	waterLevelStates      [16]uint16
	lavaLevelStates       [16]uint16
	wireStateTable        [3][3][3][3][16]uint16
	stateObsidian         uint16
	stateCobblestone      uint16
	stateWetSponge        uint16
	stateDrySponge        uint16
	stateKelpTip          uint16
	stateCaveVinesTip     [2]uint16 // 0=berries false, 1=berries true
	stateWeepingVinesTip  uint16
	stateTwistingVinesTip uint16
	stateMelonStem7       uint16
	statePumpkinStem7     uint16
)

func ensureBlockUpdateTables() {
	buTableOnce.Do(buildBlockUpdateTables)
}

func buWireConnIdx(s string) uint8 {
	switch s {
	case "side":
		return wireConnSide
	case "up":
		return wireConnUp
	default:
		return wireConnNone
	}
}

func lookupSinglePropOverride(lookup *blockStateLookup, props map[string]string, key, value string) (uint16, bool) {
	if lookup == nil {
		return StateAir, false
	}
	idx := 0
	for i := range lookup.axes {
		ax := &lookup.axes[i]
		valIdx := ax.defaultIdx
		var override string
		var present bool
		if ax.key == key {
			override = value
			present = true
		} else if props != nil {
			override, present = props[ax.key]
		}
		if present {
			if ax.valueMap != nil {
				vi, ok := ax.valueMap[override]
				if !ok {
					return lookup.defaultID, true
				}
				valIdx = vi
			} else {
				found := -1
				for j, v := range ax.values {
					if v == override {
						found = j
						break
					}
				}
				if found < 0 {
					return lookup.defaultID, true
				}
				valIdx = found
			}
		}
		idx += valIdx * ax.stride
	}
	if idx < len(lookup.table) {
		if encoded := lookup.table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.defaultID, true
}

func computeCanWireConnectHorizontally(name string, props map[string]string, dirFromWireToNeighbor string) bool {
	switch name {
	case "minecraft:redstone_wire", "minecraft:redstone_block",
		"minecraft:lever", "minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:comparator", "minecraft:jukebox", "minecraft:target", "minecraft:daylight_detector",
		"minecraft:trapped_chest", "minecraft:lectern", "minecraft:tripwire_hook",
		"minecraft:lightning_rod", "minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
		"minecraft:detector_rail":
		return true
	case "minecraft:repeater":
		facing := props["facing"]
		return facing == dirFromWireToNeighbor || oppositeDirection(facing) == dirFromWireToNeighbor
	case "minecraft:observer":
		return props["facing"] == dirFromWireToNeighbor
	}
	return strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") || strings.HasSuffix(name, "lightning_rod")
}

func computeRedstoneSupportOf(name string, props map[string]string) (BlockPos, bool) {
	if name == "minecraft:lever" || strings.HasSuffix(name, "_button") {
		return attachedSupportPos(0, 0, 0, props)
	}
	if name == "minecraft:tripwire_hook" {
		return wallSupportPos(0, 0, 0, name, props)
	}
	if name == "minecraft:observer" {
		bx, by, bz := ObserverOutputPos(0, 0, 0, props["facing"])
		return BlockPos{X: bx, Y: by, Z: bz}, true
	}
	if strings.HasSuffix(name, "lightning_rod") {
		if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
			return BlockPos{X: dx, Y: dy, Z: dz}, true
		}
	}
	if strings.HasSuffix(name, "_pressure_plate") || name == "minecraft:detector_rail" ||
		name == "minecraft:lectern" || name == "minecraft:sculk_sensor" || name == "minecraft:calibrated_sculk_sensor" {
		return BlockPos{X: 0, Y: -1, Z: 0}, true
	}
	if name == "minecraft:repeater" || name == "minecraft:comparator" {
		dx, dz := RepeaterOutputOffset(props["facing"])
		return BlockPos{X: dx, Y: 0, Z: dz}, true
	}
	if name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" {
		return BlockPos{X: 0, Y: 1, Z: 0}, true
	}
	return BlockPos{}, false
}

func computePistonDestroyOnPush(state uint16, name string, air, standaloneFluid bool) bool {
	if air || standaloneFluid || IsBubbleColumnBlock(state) {
		return true
	}
	if isPlantRequiringSoil(name) || isLeafBlockName(name) || IsCopperGolemStatueBlock(state) {
		return true
	}
	if strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_bed") ||
		strings.HasSuffix(name, "_candle") || strings.HasSuffix(name, "_amethyst_bud") ||
		strings.HasSuffix(name, "_coral_fan") || strings.HasSuffix(name, "_coral_wall_fan") ||
		(strings.HasSuffix(name, "_head") && name != "minecraft:piston_head") ||
		strings.HasSuffix(name, "_skull") ||
		(strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor")) ||
		strings.HasSuffix(name, "shulker_box") ||
		strings.HasSuffix(name, "_lantern") ||
		strings.HasPrefix(name, "minecraft:potted_") ||
		IsCandleCakeBlockName(name) ||
		IsCoralPlantOrFloorFanName(name) {
		return true
	}
	switch name {
	case "minecraft:fire", "minecraft:soul_fire", "minecraft:cobweb", "minecraft:snow",
		"minecraft:moss_carpet", "minecraft:pale_moss_carpet",
		"minecraft:torch", "minecraft:wall_torch", "minecraft:soul_torch", "minecraft:soul_wall_torch",
		"minecraft:redstone_torch", "minecraft:redstone_wall_torch",
		"minecraft:copper_torch", "minecraft:copper_wall_torch",
		"minecraft:redstone_wire", "minecraft:repeater", "minecraft:comparator",
		"minecraft:lever", "minecraft:tripwire", "minecraft:tripwire_hook",
		"minecraft:ladder", "minecraft:vine", "minecraft:glow_lichen", "minecraft:sculk_vein", "minecraft:resin_clump",
		"minecraft:tall_grass", "minecraft:large_fern", "minecraft:sunflower",
		"minecraft:lilac", "minecraft:rose_bush", "minecraft:peony", "minecraft:pitcher_plant", "minecraft:pitcher_crop",
		"minecraft:Chorus_plant", "minecraft:chorus_plant", "minecraft:chorus_flower",
		"minecraft:pointed_dripstone", "minecraft:hanging_roots", "minecraft:spore_blossom",
		"minecraft:cave_vines", "minecraft:cave_vines_plant",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:sugar_cane", "minecraft:cactus", "minecraft:cactus_flower", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass",
		"minecraft:bamboo", "minecraft:bamboo_sapling", "minecraft:mangrove_propagule", "minecraft:sea_pickle",
		"minecraft:cocoa", "minecraft:nether_wart", "minecraft:golden_dandelion",
		"minecraft:pumpkin", "minecraft:carved_pumpkin", "minecraft:jack_o_lantern", "minecraft:melon",
		"minecraft:flower_pot", "minecraft:candle", "minecraft:bell", "minecraft:dragon_egg",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel", "minecraft:structure_void",
		"minecraft:moss_block", "minecraft:pale_moss_block", "minecraft:pale_hanging_moss",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:big_dripleaf", "minecraft:big_dripleaf_stem", "minecraft:small_dripleaf",
		"minecraft:pink_petals", "minecraft:wildflowers", "minecraft:leaf_litter",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush", "minecraft:firefly_bush",
		"minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:decorated_pot", "minecraft:amethyst_cluster", "minecraft:budding_amethyst",
		"minecraft:lily_pad", "minecraft:lantern", "minecraft:soul_lantern",
		"minecraft:scaffolding", "minecraft:cake",
		"minecraft:frogspawn", "minecraft:turtle_egg":
		return true
	}
	return false
}

func computeCanPistonPush(state uint16, name string, props map[string]string, air bool) bool {
	if air || state == StateBedrock {
		return false
	}
	if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
		return false
	}
	if strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_hanging_sign") || strings.HasSuffix(name, "_shelf") ||
		strings.HasSuffix(name, "shulker_box") {
		return false
	}
	if IsCopperChestBlock(state) || IsCopperGolemStatueBlock(state) {
		return false
	}
	switch name {
	case "minecraft:bedrock", "minecraft:obsidian", "minecraft:crying_obsidian",
		"minecraft:respawn_anchor", "minecraft:reinforced_deepslate",
		"minecraft:barrier", "minecraft:light", "minecraft:structure_block",
		"minecraft:test_block", "minecraft:test_instance_block",
		"minecraft:command_block", "minecraft:chain_command_block", "minecraft:repeating_command_block",
		"minecraft:jigsaw", "minecraft:end_portal_frame", "minecraft:end_portal",
		"minecraft:end_gateway", "minecraft:nether_portal",
		"minecraft:spawner", "minecraft:trial_spawner", "minecraft:vault",
		"minecraft:enchanting_table", "minecraft:ender_chest", "minecraft:beacon",
		"minecraft:conduit", "minecraft:lodestone", "minecraft:grindstone",
		"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:lectern", "minecraft:sculk_catalyst", "minecraft:sculk_shrieker",
		"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor", "minecraft:creaking_heart",
		"minecraft:piston_head", "minecraft:moving_piston",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:hopper", "minecraft:dropper", "minecraft:dispenser",
		"minecraft:brewing_stand", "minecraft:jukebox", "minecraft:campfire",
		"minecraft:soul_campfire", "minecraft:chiseled_bookshelf", "minecraft:decorated_pot",
		"minecraft:crafter", "minecraft:bell", "minecraft:daylight_detector",
		"minecraft:beehive", "minecraft:bee_nest", "minecraft:Suspicious_sand",
		"minecraft:suspicious_sand", "minecraft:suspicious_gravel":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		return props["extended"] != "true"
	}
	return true
}
