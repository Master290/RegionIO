// One-time builder for the flat [totalBlockStates] block-update metadata,
// fluid level, and redstone wire lookup tables.

package world

import (
	"strconv"
	"strings"
)

func buildBlockUpdateTables() {
	stateByIDOnce.Do(buildStateTable)

	if id, ok := defaultByName["minecraft:obsidian"]; ok {
		stateObsidian = id
	}
	if id, ok := defaultByName["minecraft:cobblestone"]; ok {
		stateCobblestone = id
	} else {
		stateCobblestone = StateStone
	}
	if id, ok := defaultByName["minecraft:wet_sponge"]; ok {
		stateWetSponge = id
	}
	if id, ok := defaultByName["minecraft:sponge"]; ok {
		stateDrySponge = id
	}
	if id, ok := defaultByName["minecraft:kelp"]; ok {
		stateKelpTip = id
	}
	if id, ok := nameToStateID("minecraft:cave_vines", map[string]string{"berries": "false"}); ok {
		stateCaveVinesTip[0] = id
	}
	if id, ok := nameToStateID("minecraft:cave_vines", map[string]string{"berries": "true"}); ok {
		stateCaveVinesTip[1] = id
	}
	if id, ok := defaultByName["minecraft:weeping_vines"]; ok {
		stateWeepingVinesTip = id
	}
	if id, ok := defaultByName["minecraft:twisting_vines"]; ok {
		stateTwistingVinesTip = id
	}
	if id, ok := nameToStateID("minecraft:melon_stem", map[string]string{"age": "7"}); ok {
		stateMelonStem7 = id
	}
	if id, ok := nameToStateID("minecraft:pumpkin_stem", map[string]string{"age": "7"}); ok {
		statePumpkinStem7 = id
	}

	nameToTypeID := make(map[string]uint16, len(defaultByName))
	var nextTypeID uint16 = 1

	for rawID := 0; rawID < totalBlockStates; rawID++ {
		id := uint16(rawID)
		info := stateByIDTable[rawID]
		name := info.Name
		if name == "" {
			continue
		}
		props := info.Properties
		lookup := blockLookupByName[name]

		typeID := nameToTypeID[name]
		if typeID == 0 {
			typeID = nextTypeID
			nextTypeID++
			nameToTypeID[name] = typeID
		}

		var m buStateMeta
		m.blockTypeID = typeID
		m.supportDir = buDirNone
		m.rsDir = buDirNone

		var flags uint64
		air := isAirState(id)
		if air {
			flags |= buFlagAir
		}

		// --- Fluid classification ---
		var fk fluidKind
		var flvl int
		var standalone bool
		waterlogged := props["waterlogged"] == "true"
		switch name {
		case "minecraft:water":
			fk = fluidWater
			flvl, _ = strconv.Atoi(props["level"])
			standalone = true
			if flvl >= 0 && flvl < 16 {
				waterLevelStates[flvl] = id
			}
		case "minecraft:lava":
			fk = fluidLava
			flvl, _ = strconv.Atoi(props["level"])
			standalone = true
			if flvl >= 0 && flvl < 16 {
				lavaLevelStates[flvl] = id
			}
		case "minecraft:bubble_column", "minecraft:kelp", "minecraft:kelp_plant",
			"minecraft:seagrass", "minecraft:tall_seagrass":
			fk = fluidWater
			flvl = 0
		default:
			if waterlogged {
				fk = fluidWater
				flvl = 0
			}
		}
		fi := uint8(fk) & buFluidKindMask
		fi |= (uint8(flvl) & buFluidLevelMask) << buFluidLevelShift
		if standalone {
			fi |= buFluidStandalone
		}
		if waterlogged {
			fi |= buFluidWaterlog
		}
		m.fluidInfo = fi

		// --- canFluidReplace (non-standalone-fluid case) ---
		if air || IsPowderSnowBlock(id) || IsSnowLayerBlock(id) {
			flags |= buFlagCanFluidReplaceNonFluid
		} else if !standalone && stateFlags(id)&flagBlocksMotion == 0 && props["waterlogged"] == "" &&
			!strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_sign") && !strings.HasSuffix(name, "_banner") {
			switch name {
			case "minecraft:ladder", "minecraft:sugar_cane", "minecraft:bubble_column",
				"minecraft:nether_portal", "minecraft:end_portal", "minecraft:end_gateway",
				"minecraft:structure_void",
				"minecraft:cactus", "minecraft:kelp", "minecraft:kelp_plant",
				"minecraft:seagrass", "minecraft:tall_seagrass":
			default:
				flags |= buFlagCanFluidReplaceNonFluid
			}
		}

		// --- Sturdy / soil / snow / falling / concrete powder ---
		if !air && !standalone {
			if isFaceSturdy(id) || isSolidState(id) ||
				strings.HasSuffix(name, "_leaves") || strings.HasSuffix(name, "_glass") {
				flags |= buFlagSturdySupport
			}
		}
		switch name {
		case "minecraft:grass_block", "minecraft:dirt", "minecraft:coarse_dirt",
			"minecraft:podzol", "minecraft:rooted_dirt", "minecraft:mycelium",
			"minecraft:farmland", "minecraft:mud", "minecraft:muddy_mangrove_roots",
			"minecraft:moss_block", "minecraft:pale_moss_block":
			flags |= buFlagSoilOrFarmland | buFlagSugarCaneSoil
		case "minecraft:sand", "minecraft:red_sand", "minecraft:suspicious_sand":
			flags |= buFlagSugarCaneSoil
		}
		if name == "minecraft:sand" || name == "minecraft:red_sand" {
			flags |= buFlagSandOrRedSand
		}
		switch name {
		case "minecraft:snow", "minecraft:snow_block", "minecraft:powder_snow":
			flags |= buFlagSnowBlockOrLayer
		}
		switch name {
		case "minecraft:sand", "minecraft:red_sand", "minecraft:gravel",
			"minecraft:suspicious_sand", "minecraft:suspicious_gravel",
			"minecraft:dragon_egg",
			"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil":
			flags |= buFlagFallingBlock
		default:
			if strings.HasSuffix(name, "_concrete_powder") {
				flags |= buFlagFallingBlock | buFlagConcretePowder
				if concID, ok := defaultByName[strings.TrimSuffix(name, "_powder")]; ok {
					m.toggleState = concID
				}
			}
		}
		if name == "minecraft:anvil" || name == "minecraft:chipped_anvil" || name == "minecraft:damaged_anvil" {
			flags |= buFlagAnvil
		}
		if name == "minecraft:sponge" {
			flags |= buFlagSponge
		}
		if name == "minecraft:wet_sponge" {
			flags |= buFlagWetSponge
		}
		if name == "minecraft:redstone_wire" {
			flags |= buFlagRedstoneWire
			n := buWireConnIdx(props["north"])
			s := buWireConnIdx(props["south"])
			e := buWireConnIdx(props["east"])
			w := buWireConnIdx(props["west"])
			p, _ := strconv.Atoi(props["power"])
			if p >= 0 && p <= MaxRedstonePower {
				wireStateTable[n][s][e][w][p] = id
			}
		}
		if name == "minecraft:observer" {
			flags |= buFlagObserver
		}
		if name == "minecraft:note_block" {
			flags |= buFlagNoteBlock
		}
		if IsTNTBlock(id) {
			flags |= buFlagTNT
		}
		if IsCopperBulbBlock(id) {
			flags |= buFlagCopperBulb
		}
		if IsBellBlock(id) {
			flags |= buFlagBell
		}
		if IsFenceGateBlock(id) {
			flags |= buFlagFenceGate
		}
		if name == "minecraft:nether_portal" {
			flags |= buFlagNetherPortal
		}
		if IsBubbleColumnBlock(id) {
			flags |= buFlagBubbleColumn
		}
		if name == "minecraft:tripwire" || name == "minecraft:tripwire_hook" {
			flags |= buFlagTripwireOrHook
		}
		if name == "minecraft:dispenser" || name == "minecraft:dropper" {
			flags |= buFlagDispenserOrDropper
		}
		if name == "minecraft:trapped_chest" {
			flags |= buFlagTrappedChest
		}
		if name == "minecraft:barrel" {
			flags |= buFlagBarrel
		}
		if name == "minecraft:ender_chest" {
			flags |= buFlagEnderChest
		}
		if name == "minecraft:chest" || name == "minecraft:trapped_chest" || IsCopperChestBlock(id) {
			flags |= buFlagPairableChest
		}
		if strings.HasSuffix(name, "_button") {
			flags |= buFlagButton
			if name == "minecraft:stone_button" || name == "minecraft:polished_blackstone_button" {
				m.extraByte = StoneButtonTickDelay
			} else {
				flags |= buFlagProjectileButton
				m.extraByte = WoodButtonTickDelay
			}
		}
		if strings.HasSuffix(name, "_pressure_plate") {
			flags |= buFlagPressurePlate
			if name == "minecraft:stone_pressure_plate" || name == "minecraft:polished_blackstone_pressure_plate" {
				flags |= buFlagMobOnlyPlate
			}
			if name == "minecraft:light_weighted_pressure_plate" || name == "minecraft:heavy_weighted_pressure_plate" {
				flags |= buFlagWeightedPlate
			}
		}
		if strings.HasSuffix(name, "lightning_rod") {
			flags |= buFlagLightningRod
		}
		if IsLiveCoralAny(id) {
			flags |= buFlagLiveCoral
		}
		if isRemovableAquaticPlant(id) {
			flags |= buFlagRemovableAquatic
		}
		if waterlogged || name == "minecraft:seagrass" || name == "minecraft:tall_seagrass" ||
			name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
			flags |= buFlagWaterReplacement
		}
		if props["half"] == "upper" {
			flags |= buFlagUpperHalf
		}
		if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
			flags |= buFlagDoor
		}
		if strings.HasSuffix(name, "_trapdoor") {
			flags |= buFlagTrapdoor
		}
		if name == "minecraft:repeater" {
			flags |= buFlagRepeater
			d, err := strconv.Atoi(props["delay"])
			if err != nil || d < 1 {
				d = 1
			} else if d > 4 {
				d = 4
			}
			m.extraByte = uint8(d)
		}
		if name == "minecraft:comparator" {
			flags |= buFlagComparator
		}
		if name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" {
			flags |= buFlagRedstoneTorch
			if name == "minecraft:redstone_wall_torch" {
				flags |= buFlagRedstoneWallTorch
			}
		}
		if name == "minecraft:piston" || name == "minecraft:sticky_piston" {
			flags |= buFlagPistonBase
		}
		if name == "minecraft:sugar_cane" {
			flags |= buFlagSugarCane
		}
		if name == "minecraft:cactus" {
			flags |= buFlagCactus
		}
		if name == "minecraft:frosted_ice" {
			flags |= buFlagFrostedIce
		}
		if name == "minecraft:pointed_dripstone" {
			flags |= buFlagPointedDripstone
		}

		// --- Redstone component & conductive solid & analog output ---
		rsComp := isRedstoneComponentName(name)
		if rsComp {
			flags |= buFlagRedstoneComponent
		}
		if !air && fk == fluidNone {
			conductive := true
			if rsComp &&
				name != "minecraft:note_block" &&
				name != "minecraft:dispenser" &&
				name != "minecraft:dropper" &&
				name != "minecraft:crafter" &&
				name != "minecraft:redstone_lamp" &&
				name != "minecraft:target" &&
				!IsCommandBlockName(name) &&
				name != "minecraft:structure_block" {
				conductive = false
			}
			if conductive && (strings.HasSuffix(name, "_glass") || strings.HasSuffix(name, "_stained_glass") ||
				strings.HasSuffix(name, "_glass_pane") || strings.HasSuffix(name, "_leaves") ||
				strings.HasSuffix(name, "_slab") || strings.HasSuffix(name, "_stairs") ||
				strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_fence_gate") ||
				strings.HasSuffix(name, "_wall") || strings.HasSuffix(name, "_carpet") ||
				strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_banner") ||
				strings.HasSuffix(name, "_bed") || strings.HasSuffix(name, "_candle") ||
				strings.HasSuffix(name, "_amethyst_bud")) {
				conductive = false
			}
			if conductive {
				switch name {
				case "minecraft:glowstone", "minecraft:sea_lantern", "minecraft:ice",
					"minecraft:frosted_ice", "minecraft:beacon", "minecraft:conduit",
					"minecraft:TNT", "minecraft:tnt", "minecraft:Hopper", "minecraft:hopper",
					"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron",
					"minecraft:powder_snow_cauldron", "minecraft:scaffolding", "minecraft:ladder",
					"minecraft:cobweb", "minecraft:snow", "minecraft:Azalea", "minecraft:azalea",
					"minecraft:flowering_azalea", "minecraft:spawner", "minecraft:trial_spawner",
					"minecraft:vault", "minecraft:end_portal_frame", "minecraft:enchanting_table",
					"minecraft:lectern", "minecraft:composter", "minecraft:bamboo",
					"minecraft:cactus", "minecraft:sugar_cane", "minecraft:anvil",
					"minecraft:chipped_anvil", "minecraft:damaged_anvil", "minecraft:farmland",
					"minecraft:dirt_path", "minecraft:sculk_shrieker", "minecraft:decorated_pot":
					conductive = false
				}
			}
			if conductive && isSolidState(id) {
				flags |= buFlagConductiveSolid
			}
		}

		// --- hasAnalogOutputSignal ---
		switch name {
		case "minecraft:jukebox", "minecraft:lectern", "minecraft:composter",
			"minecraft:cauldron", "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron",
			"minecraft:cake", "minecraft:end_portal_frame", "minecraft:respawn_anchor",
			"minecraft:beehive", "minecraft:bee_nest", "minecraft:brewing_stand",
			"minecraft:sculk_sensor", "minecraft:calibrated_sculk_sensor",
			"minecraft:dispenser", "minecraft:dropper", "minecraft:hopper",
			"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
			"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
			"minecraft:chiseled_bookshelf", "minecraft:decorated_pot", "minecraft:crafter",
			"minecraft:command_block", "minecraft:repeating_command_block", "minecraft:chain_command_block",
			"minecraft:detector_rail":
			flags |= buFlagHasAnalogOutput
		default:
			if IsCandleCakeBlockName(name) || IsCopperBulbBlock(id) || IsCopperGolemStatueBlock(id) ||
				IsCopperChestBlock(id) || strings.HasSuffix(name, "shulker_box") {
				flags |= buFlagHasAnalogOutput
			}
		}

		// --- Piston push / destroy rules ---
		if computePistonDestroyOnPush(id, name, air, standalone) {
			flags |= buFlagPistonDestroyOnPush
		}
		if computeCanPistonPush(id, name, props, air) {
			flags |= buFlagCanPistonPush
		}

		// --- Placement / Schedule / Cleanup / Post-placement / Partner-break fast gates ---
		if flags&buFlagConcretePowder != 0 || IsFireBlock(id) || IsSoulFireBlock(id) ||
			IsNoteBlock(id) || CanBlockBeWaterlogged(id) ||
			(strings.HasSuffix(name, "_slab") && props["type"] == "double" && props["waterlogged"] == "true") ||
			IsScaffoldingBlock(id) || IsPointedDripstoneBlock(id) || name == "minecraft:farmland" ||
			IsLanternBlock(id) || IsCandleBlock(id) || IsStairsBlock(id) || IsFenceBlock(id) ||
			IsPaneOrBarsBlock(id) || IsWallBlock(id) || IsSkullOrHeadBlock(id) || IsFenceGateBlock(id) ||
			IsBellBlock(id) || IsPaleHangingMossBlock(id) || IsCopperBulbBlock(id) ||
			name == "minecraft:campfire" || name == "minecraft:soul_campfire" ||
			IsChorusPlantBlock(id) || IsMultifaceGrowthBlock(id) || props["snowy"] != "" {
			flags |= buFlagNeedsPlacementReaction
		}

		if flags&buFlagFallingBlock != 0 || IsScaffoldingBlock(id) || IsPointedDripstoneBlock(id) ||
			name == "minecraft:farmland" || (name == "minecraft:composter" && props["level"] == "7") ||
			flags&buFlagLiveCoral != 0 || fk != fluidNone ||
			name == "minecraft:soul_sand" || name == "minecraft:magma_block" || IsFireBlock(id) {
			flags |= buFlagScheduleCandidate
		}

		if name == "minecraft:piston" || name == "minecraft:sticky_piston" ||
			name == "minecraft:piston_head" || name == "minecraft:moving_piston" ||
			flags&buFlagPairableChest != 0 || strings.HasSuffix(name, "_bed") ||
			((props["half"] == "lower" || props["half"] == "upper") && (isDoubleHeightBlock(name) || name == "minecraft:pitcher_crop")) {
			flags |= buFlagHasPartnerBreak
		}

		if name == "minecraft:observer" || name == "minecraft:piston" || name == "minecraft:sticky_piston" ||
			name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch" ||
			name == "minecraft:nether_portal" || IsCommandBlock(id) || IsStructureBlock(id) ||
			IsJigsawBlock(id) || IsBrushableBlock(id) {
			flags |= buFlagNeedsOldStateCleanup
		}

		if IsAnyFireBlock(id) || IsFrostedIceBlock(id) || name == "minecraft:wet_sponge" ||
			name == "minecraft:sponge" || fk != fluidNone ||
			name == "minecraft:blue_ice" || name == "minecraft:soul_soil" ||
			IsCopperDoorBlock(id) || IsCopperChestBlock(id) || flags&buFlagHasPartnerBreak != 0 ||
			flags&buFlagTripwireOrHook != 0 || IsPointedDripstoneBlock(id) ||
			isLogOrStemBlockName(name) || isLeafBlockName(name) ||
			IsCopperBulbBlock(id) || IsCopperGolemStatueBlock(id) {
			flags |= buFlagPostPlacementSpecial
		}

		// --- Support kind & direction ---
		switch {
		case name == "minecraft:nether_portal":
			m.supportKind = supportNetherPortal
		case name == "minecraft:piston_head":
			m.supportKind = supportPistonHead
		case props["snowy"] != "":
			m.supportKind = supportSnowy
			if props["snowy"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "snowy", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "snowy", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:note_block":
			m.supportKind = supportNoteBlock
		case name == "minecraft:campfire" || name == "minecraft:soul_campfire":
			m.supportKind = supportCampfire
		case IsCandleBlockName(name):
			m.supportKind = supportCandle
			if waterlogged && props["lit"] == "true" {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:soul_fire":
			m.supportKind = supportSoulFire
		case name == "minecraft:fire":
			m.supportKind = supportFire
		case IsStairsBlock(id):
			m.supportKind = supportStairs
		case IsFenceBlock(id):
			m.supportKind = supportFence
		case IsPaneOrBarsBlock(id):
			m.supportKind = supportPaneOrBars
		case IsWallBlock(id):
			m.supportKind = supportWall
		case IsFenceGateBlock(id):
			m.supportKind = supportFenceGate
		case name == "minecraft:bell":
			m.supportKind = supportBell
		case name == "minecraft:vine":
			m.supportKind = supportVine
		case name == "minecraft:glow_lichen":
			m.supportKind = supportGlowLichen
		case name == "minecraft:sculk_vein" || name == "minecraft:resin_clump":
			m.supportKind = supportSculkVein
		case name == "minecraft:pale_hanging_moss":
			m.supportKind = supportPaleHangingMoss
		case IsAmethystBudOrClusterBlock(id):
			m.supportKind = supportAmethyst
		case IsChorusPlantBlock(id) || IsChorusFlowerBlock(id):
			m.supportKind = supportChorus
		case name == "minecraft:pointed_dripstone":
			m.supportKind = supportPointedDripstone
		default:
			if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
				m.supportKind = supportWallMounted
				m.supportDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
			} else if requiresCeilingSupport(name, props) {
				m.supportKind = supportCeiling
			} else if name == "minecraft:cactus" {
				m.supportKind = supportCactus
			} else if name == "minecraft:sugar_cane" {
				m.supportKind = supportSugarCane
			} else if name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
				m.supportKind = supportKelp
			} else if isDoubleHeightBlock(name) {
				m.supportKind = supportDoubleHeight
			} else if name == "minecraft:pitcher_crop" {
				m.supportKind = supportPitcherCrop
			} else if isPlantRequiringSoil(name) {
				m.supportKind = supportPlant
			} else if name == "minecraft:cocoa" {
				m.supportKind = supportCocoa
			} else if name == "minecraft:farmland" {
				m.supportKind = supportFarmland
			} else if requiresFloorSupport(name, props) {
				m.supportKind = supportFloor
			}
		}

		// --- Redstone wire connect mask (bits 0..3) & wire point mask (bits 4..7) ---
		var wireMasks uint8
		for i, d := range cardinalDirs {
			if computeCanWireConnectHorizontally(name, props, d.name) {
				wireMasks |= 1 << uint(i)
			}
		}
		if name == "minecraft:redstone_wire" {
			for i, d := range cardinalDirs {
				if isWirePointingToward(props, d.name, d.opposite) {
					wireMasks |= 1 << uint(i+4)
				}
			}
		}
		m.wireMasks = wireMasks

		// --- Redstone mechanism kind (propagateRedstoneAround) ---
		switch {
		case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
			m.mechKind = mechRedstoneTorch
			if props["lit"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:repeater":
			m.mechKind = mechRepeater
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
			if props["locked"] == "true" {
				flags |= buFlagLockedOrSubtract
				if flipped, ok := lookupSinglePropOverride(lookup, props, "locked", "false"); ok {
					m.auxState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "locked", "true"); ok {
					m.auxState = flipped
				}
			}
		case name == "minecraft:comparator":
			m.mechKind = mechComparator
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
			if props["mode"] == "subtract" {
				flags |= buFlagLockedOrSubtract
				if flipped, ok := lookupSinglePropOverride(lookup, props, "mode", "compare"); ok {
					m.auxState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "mode", "subtract"); ok {
					m.auxState = flipped
				}
			}
		case flags&buFlagDoor != 0:
			m.mechKind = mechDoor
		case flags&buFlagTrapdoor != 0:
			m.mechKind = mechTrapdoor
		case flags&buFlagFenceGate != 0:
			m.mechKind = mechFenceGate
		case name == "minecraft:redstone_lamp":
			m.mechKind = mechRedstoneLamp
			if props["lit"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "lit", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:note_block":
			m.mechKind = mechNoteBlock
		case name == "minecraft:dispenser" || name == "minecraft:dropper":
			m.mechKind = mechDispenser
			if props["triggered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "triggered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "triggered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:crafter":
			m.mechKind = mechCrafter
		case IsCommandBlockName(name):
			m.mechKind = mechCommandBlock
		case name == "minecraft:structure_block":
			m.mechKind = mechStructureBlock
		case name == "minecraft:hopper":
			m.mechKind = mechHopper
			if props["enabled"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "enabled", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "enabled", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:powered_rail" || name == "minecraft:activator_rail":
			m.mechKind = mechRail
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:piston" || name == "minecraft:sticky_piston":
			m.mechKind = mechPiston
		case IsSkullOrHeadBlockName(name):
			m.mechKind = mechSkull
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		}

		// Additional toggle states for inputs/sensors
		switch {
		case name == "minecraft:lever":
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case flags&buFlagButton != 0 || flags&buFlagLightningRod != 0:
			if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		case name == "minecraft:target":
			if zero, ok := lookupSinglePropOverride(lookup, props, "power", "0"); ok {
				m.toggleState = zero
			}
		case flags&buFlagPressurePlate != 0:
			if flags&buFlagWeightedPlate != 0 {
				if zero, ok := lookupSinglePropOverride(lookup, props, "power", "0"); ok {
					m.toggleState = zero
				}
			} else if props["powered"] == "true" {
				flags |= buFlagPoweredOrLit
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "false"); ok {
					m.toggleState = flipped
				}
			} else {
				if flipped, ok := lookupSinglePropOverride(lookup, props, "powered", "true"); ok {
					m.toggleState = flipped
				}
			}
		}

		// --- Redstone source metadata (emittedSignalFromSource) ---
		switch name {
		case "minecraft:redstone_block":
			m.rsSourceKind = rsSourceWeakOnly
			m.rsPower = MaxRedstonePower
		case "minecraft:jukebox":
			m.rsSourceKind = rsSourceJukebox
		case "minecraft:target", "minecraft:daylight_detector":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceWeakOnly
			}
		case "minecraft:observer":
			if props["powered"] == "true" {
				bx, by, bz := ObserverOutputPos(0, 0, 0, props["facing"])
				m.rsSourceKind = rsSourceDirOnly
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirFromOffset(bx, by, bz)
			}
		case "minecraft:lightning_rod":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
					m.rsDir = buDirFromOffset(dx, dy, dz)
				}
			}
		case "minecraft:tripwire_hook":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:lectern", "minecraft:detector_rail":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirDown
			}
		case "minecraft:trapped_chest":
			m.rsSourceKind = rsSourceTrappedChest
		case "minecraft:lever":
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceAttached
				m.rsPower = MaxRedstonePower
				if sup, ok := attachedSupportPos(0, 0, 0, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:redstone_torch":
			if props["lit"] == "true" {
				m.rsSourceKind = rsSourceTorch
				m.rsPower = MaxRedstonePower
				m.rsDir = buDirDown
			}
		case "minecraft:redstone_wall_torch":
			if props["lit"] == "true" {
				m.rsSourceKind = rsSourceTorch
				m.rsPower = MaxRedstonePower
				if sup, ok := wallSupportPos(0, 0, 0, name, props); ok {
					m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
				}
			}
		case "minecraft:repeater":
			outDX, outDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(outDX, 0, outDZ)
			if props["powered"] == "true" {
				m.rsSourceKind = rsSourceDirOnly
				m.rsPower = MaxRedstonePower
			}
		case "minecraft:comparator":
			outDX, outDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(outDX, 0, outDZ)
			m.rsSourceKind = rsSourceComparator
		case "minecraft:light_weighted_pressure_plate", "minecraft:heavy_weighted_pressure_plate",
			"minecraft:sculk_sensor":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceAttached
				m.rsDir = buDirDown
			}
		case "minecraft:calibrated_sculk_sensor":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			inDX, inDZ := RepeaterOutputOffset(props["facing"])
			m.rsDir = buDirFromOffset(inDX, 0, inDZ)
			if p > 0 {
				m.rsSourceKind = rsSourceCalibSculk
			}
		case "minecraft:redstone_wire":
			p, _ := strconv.Atoi(props["power"])
			p = clampPower(p)
			m.rsPower = uint8(p)
			if p > 0 {
				m.rsSourceKind = rsSourceWire
			}
		default:
			if flags&buFlagLightningRod != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					if dx, dy, dz, ok := directionOffset3D(oppositeDirection(props["facing"])); ok {
						m.rsDir = buDirFromOffset(dx, dy, dz)
					}
				}
			} else if flags&buFlagButton != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					if sup, ok := attachedSupportPos(0, 0, 0, props); ok {
						m.rsDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
					}
				}
			} else if flags&buFlagPressurePlate != 0 {
				if props["powered"] == "true" {
					m.rsSourceKind = rsSourceAttached
					m.rsPower = MaxRedstonePower
					m.rsDir = buDirDown
				}
			}
		}

		// --- redstoneSupportOf direction ---
		// Note: supportDir is used for wallSupportPos on supportWallMounted blocks;
		// for redstone blocks that are NOT wall-mounted (e.g. repeater, observer, floor lever,
		// standing redstone_torch, pressure_plate, lightning_rod), store redstoneSupportOf dir in supportDir
		// ONLY if m.supportKind != supportWallMounted; wait: wall-mounted lever/button/tripwire_hook/wall_torch
		// have redstoneSupportOf == wallSupportPos (except redstone_wall_torch where redstoneSupportOf is UP!).
		// To avoid any collision with wallSupportPos, redstoneSupportOf for redstone_wall_torch is always (0, +1, 0),
		// handled explicitly! Let's record buFlagHasRedstoneSupport and compute dir cleanly.
		if sup, ok := computeRedstoneSupportOf(name, props); ok {
			flags |= buFlagHasRedstoneSupport
			if m.supportKind != supportWallMounted {
				m.supportDir = buDirFromOffset(sup.X, sup.Y, sup.Z)
			}
		}

		// --- UpdateRedstone scheduled tick dispatch kind ---
		switch {
		case flags&buFlagButton != 0:
			m.redstoneTickKind = rsTickButton
		case flags&buFlagPressurePlate != 0:
			m.redstoneTickKind = rsTickPressurePlate
		case name == "minecraft:redstone_lamp":
			m.redstoneTickKind = rsTickRedstoneLamp
		case name == "minecraft:observer":
			m.redstoneTickKind = rsTickObserver
		case name == "minecraft:target":
			m.redstoneTickKind = rsTickTarget
		case flags&buFlagLightningRod != 0:
			m.redstoneTickKind = rsTickLightningRod
		case name == "minecraft:tripwire":
			m.redstoneTickKind = rsTickTripwire
		case name == "minecraft:tripwire_hook":
			m.redstoneTickKind = rsTickTripwireHook
		case name == "minecraft:piston" || name == "minecraft:sticky_piston":
			m.redstoneTickKind = rsTickPiston
		case name == "minecraft:repeater":
			m.redstoneTickKind = rsTickRepeater
		case name == "minecraft:comparator":
			m.redstoneTickKind = rsTickComparator
		case name == "minecraft:redstone_torch" || name == "minecraft:redstone_wall_torch":
			m.redstoneTickKind = rsTickRedstoneTorch
		case name == "minecraft:dispenser" || name == "minecraft:dropper":
			m.redstoneTickKind = rsTickDispenser
		case name == "minecraft:crafter":
			m.redstoneTickKind = rsTickCrafter
		case IsCommandBlockName(name):
			m.redstoneTickKind = rsTickCommandBlock
		case name == "minecraft:composter":
			m.redstoneTickKind = rsTickComposter
		case name == "minecraft:cauldron" || name == "minecraft:water_cauldron":
			m.redstoneTickKind = rsTickCauldron
		case name == "minecraft:farmland":
			m.redstoneTickKind = rsTickFarmland
		case name == "minecraft:frosted_ice":
			m.redstoneTickKind = rsTickFrostedIce
		case name == "minecraft:open_eyeblossom" || name == "minecraft:closed_eyeblossom":
			m.redstoneTickKind = rsTickEyeblossom
		}

		m.flags = flags
		buStateTable[rawID] = m
	}
}
