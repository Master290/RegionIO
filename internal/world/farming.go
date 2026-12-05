// Core farming random-tick engine, per-cache farming state, light queries,
// and farmland hydration, drying, trampling, and hoe-tilling mechanics.

package world

import (
	"math/bits"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// DefaultRandomTickSpeed is vanilla Minecraft's default gamerule randomTickSpeed
// (3 random block picks per non-empty 16x16x16 chunk section per game tick).
const DefaultRandomTickSpeed = 3

// ---------------------------------------------------------------------------
// Precomputed [totalBlockStates] Random-Tick & Farming Lookup Tables
// ---------------------------------------------------------------------------

// Random-tick dispatch kinds packed into the lower 7 bits of farmingRTDispatch.
// Bit 7 (rtTickableBit) mirrors IsRandomTickableBlock(state) exactly, so the
// 20-TPS section scanner only reads a single L1-cached byte per sampled block.
const (
	rtTickableBit uint8 = 0x80
	rtKindMask    uint8 = 0x7F
)

const (
	rtNone uint8 = iota
	rtWheat
	rtCarrots
	rtPotatoes
	rtBeetroots
	rtTorchflowerCrop
	rtPitcherCrop
	rtMelonStem
	rtPumpkinStem
	rtNetherWart
	rtCocoa
	rtSweetBerryBush
	rtFarmland
	rtSugarCane
	rtCactus
	rtBambooSapling
	rtBamboo
	rtKelp
	rtMushroom
	rtEyeblossom
	rtGrassBlock
	rtMycelium
	rtNylium
	rtVines
	rtSapling
	rtPointedDripstone
	rtBuddingAmethyst
	rtChorusFlower
	rtTurtleEgg
	rtSnow
	rtIce
	rtFrostedIce
	rtLeaves
	rtCopper
	rtLava
)

// Boolean block-state flags packed into farmingFlags[state].
const (
	ffHasWaterFluid uint32 = 1 << iota
	ffIsSourceWater
	ffIsLava
	ffTurfBlocksSurvive
	ffSnowBlockOrLayer
	ffMaintainsFarmland
	ffValidStemFruitFloor
	ffLeafPersistent
	ffLeafWaterlogged
	ffIsLogOrStem
	ffIsJungleLog
	ffIsSaplingFlower
	ffMushroomLightOverride
	ffCanBoneMeal
	ffIsMatureFarmerCrop
	ffIsSoulSand
	ffIsSandOrRedSand
	ffPitcherLower
	ffMangroveHanging
	ffIsBeehiveOrNest
	ffIsSoilOrFarmland
	ffIsKelpOrPlant
	ffIsBigDripleafOrStem
	ffIsGrassOrDirt
	ffIsSaplingSuffix
	ffIsDaylightDetector
)

// Eyeblossom metadata packed into farmingAux[state] for rtEyeblossom states.
const (
	eyeblossomFlagOpen   uint8 = 1 << 0
	eyeblossomFlagPotted uint8 = 1 << 1
)

var (
	farmingTablesOnce sync.Once
	// 65536-entry flat tables keyed directly by uint16 state ID allow the Go
	// compiler to prove every lookup in-bounds at compile time (zero bounds
	// checks), while only indices < totalBlockStates (~29.9 KB for dispatch)
	// are ever touched in CPU cache.
	farmingRTDispatch    [65536]uint8
	farmingFlags         [65536]uint32
	farmingVal           [65536]uint8
	farmingAux           [65536]uint8
	farmingNextState     [65536]uint16
	farmingLeafDistState [128][8]uint16

	// Precomputed common block state IDs (zero-alloc transitions on hot paths).
	stateFarmlandMoisture    [8]uint16
	stateGrassSnowy          [2]uint16
	stateMyceliumSnowy       [2]uint16
	stateSugarCaneAge0       uint16
	stateCactusAge0          uint16
	stateCactusFlower        uint16
	stateTorchflower         uint16
	statePitcherLower        [5]uint16
	statePitcherUpper        [5]uint16
	statePumpkin             uint16
	stateMelon               uint16
	stateAttachedPumpkinStem [4]uint16
	stateAttachedMelonStem   [4]uint16
	stateBambooBase          uint16
	stateBambooSmall0        uint16
	stateBambooTop           [2][3][2]uint16 // [age 0..1][leaves 0=none,1=small,2=large][stage 0..1]
	stateKelpPlant           uint16
	stateKelpAge             [26]uint16
	stateSweetBerryAge1      uint16
	stateShortGrass          uint16
	stateTallGrassLower      uint16
	stateTallGrassUpper      uint16
	stateLargeFernLower      uint16
	stateLargeFernUpper      uint16
	stateTallSeagrassLower   uint16
	stateTallSeagrassUpper   uint16
	stateTallDryGrass        uint16
	stateShortDryGrass       uint16
	stateBonemealFlowers     [5]uint16
	stateHoneyBlock          uint16
	stateSeaPickleWet        [5]uint16 // index 1..4
	stateRootedDirt          uint16
	statePodzolNoSnow        uint16
	stateCropAges            [9][8]uint16 // [rtKind 1..8][age 0..7]
)

func ensureFarmingTables() {
	farmingTablesOnce.Do(buildFarmingTables)
}

func buildFarmingTables() {
	stateByIDOnce.Do(buildStateTable)

	// Precompute common named state IDs first so per-state transitions can reference them.
	for m := 0; m < 8; m++ {
		if id, ok := nameToStateID("minecraft:farmland", map[string]string{"moisture": strconv.Itoa(m)}); ok {
			stateFarmlandMoisture[m] = id
		}
	}
	if id, ok := nameToStateID("minecraft:grass_block", map[string]string{"snowy": "false"}); ok {
		stateGrassSnowy[0] = id
	}
	if id, ok := nameToStateID("minecraft:grass_block", map[string]string{"snowy": "true"}); ok {
		stateGrassSnowy[1] = id
	}
	if id, ok := nameToStateID("minecraft:mycelium", map[string]string{"snowy": "false"}); ok {
		stateMyceliumSnowy[0] = id
	}
	if id, ok := nameToStateID("minecraft:mycelium", map[string]string{"snowy": "true"}); ok {
		stateMyceliumSnowy[1] = id
	}
	stateSugarCaneAge0, _ = nameToStateID("minecraft:sugar_cane", map[string]string{"age": "0"})
	stateCactusAge0, _ = nameToStateID("minecraft:cactus", map[string]string{"age": "0"})
	stateCactusFlower, _ = nameToStateID("minecraft:cactus_flower", nil)
	stateTorchflower, _ = nameToStateID("minecraft:torchflower", nil)
	for age := 0; age <= 4; age++ {
		as := strconv.Itoa(age)
		statePitcherLower[age], _ = nameToStateID("minecraft:pitcher_crop", map[string]string{"age": as, "half": "lower"})
		statePitcherUpper[age], _ = nameToStateID("minecraft:pitcher_crop", map[string]string{"age": as, "half": "upper"})
	}
	statePumpkin, _ = nameToStateID("minecraft:pumpkin", nil)
	stateMelon, _ = nameToStateID("minecraft:melon", nil)
	for i, dir := range stemDirections {
		stateAttachedPumpkinStem[i], _ = nameToStateID("minecraft:attached_pumpkin_stem", map[string]string{"facing": dir.facing})
		stateAttachedMelonStem[i], _ = nameToStateID("minecraft:attached_melon_stem", map[string]string{"facing": dir.facing})
	}
	stateBambooBase, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "none", "stage": "0"})
	stateBambooSmall0, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "0", "leaves": "small", "stage": "0"})
	bambooLeaves := [3]string{"none", "small", "large"}
	for a := 0; a <= 1; a++ {
		for l := 0; l < 3; l++ {
			for s := 0; s <= 1; s++ {
				stateBambooTop[a][l][s], _ = nameToStateID("minecraft:bamboo", map[string]string{
					"age":    strconv.Itoa(a),
					"leaves": bambooLeaves[l],
					"stage":  strconv.Itoa(s),
				})
			}
		}
	}
	stateKelpPlant, _ = nameToStateID("minecraft:kelp_plant", nil)
	for age := 0; age <= 25; age++ {
		stateKelpAge[age], _ = nameToStateID("minecraft:kelp", map[string]string{"age": strconv.Itoa(age)})
	}
	stateSweetBerryAge1, _ = nameToStateID("minecraft:sweet_berry_bush", map[string]string{"age": "1"})
	stateShortGrass, _ = nameToStateID("minecraft:short_grass", nil)
	stateTallGrassLower, _ = nameToStateID("minecraft:tall_grass", map[string]string{"half": "lower"})
	stateTallGrassUpper, _ = nameToStateID("minecraft:tall_grass", map[string]string{"half": "upper"})
	stateLargeFernLower, _ = nameToStateID("minecraft:large_fern", map[string]string{"half": "lower"})
	stateLargeFernUpper, _ = nameToStateID("minecraft:large_fern", map[string]string{"half": "upper"})
	stateTallSeagrassLower, _ = nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "lower"})
	stateTallSeagrassUpper, _ = nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "upper"})
	stateTallDryGrass, _ = nameToStateID("minecraft:tall_dry_grass", nil)
	stateShortDryGrass, _ = nameToStateID("minecraft:short_dry_grass", nil)
	for i, fn := range bonemealFlowers {
		stateBonemealFlowers[i], _ = nameToStateID(fn, nil)
	}
	stateHoneyBlock, _ = nameToStateID("minecraft:honey_block", nil)
	for p := 1; p <= 4; p++ {
		stateSeaPickleWet[p], _ = nameToStateID("minecraft:sea_pickle", map[string]string{
			"pickles":     strconv.Itoa(p),
			"waterlogged": "true",
		})
	}
	stateRootedDirt, _ = nameToStateID("minecraft:rooted_dirt", nil)
	statePodzolNoSnow, _ = nameToStateID("minecraft:podzol", map[string]string{"snowy": "false"})

	openEye, _ := nameToStateID("minecraft:open_eyeblossom", nil)
	closedEye, _ := nameToStateID("minecraft:closed_eyeblossom", nil)
	pottedOpenEye, _ := nameToStateID("minecraft:potted_open_eyeblossom", nil)
	pottedClosedEye, _ := nameToStateID("minecraft:potted_closed_eyeblossom", nil)

	type leafVariantKey struct {
		name        string
		persistent  bool
		waterlogged bool
	}
	leafVariants := make(map[leafVariantKey]uint8, 64)
	nextLeafVariant := uint8(1)

	for id := 0; id < totalBlockStates; id++ {
		st := uint16(id)
		info := stateByIDTable[id]
		name := info.Name
		if name == "" {
			continue
		}
		props := info.Properties

		var flags uint32
		var dispatch uint8
		var val uint8
		var aux uint8
		var nextSt uint16

		// Fluid / snow / soil / cover flags.
		hasWater := hasWaterFluid(st)
		if hasWater {
			flags |= ffHasWaterFluid
		}
		if st == StateWater || (name == "minecraft:water" && props["level"] == "0") {
			flags |= ffIsSourceWater
		}
		isLava := isLavaBlock(st)
		if isLava {
			flags |= ffIsLava
		}
		if isSnowBlockOrLayer(st) {
			flags |= ffSnowBlockOrLayer
		}
		if !isAirState(st) {
			if !(name == "minecraft:snow" && props["layers"] == "1") {
				if hasWater || isLava || lightOpacity(st) >= 15 || isFullOpaqueTurfCover(st) {
					flags |= ffTurfBlocksSurvive
				}
			}
		}

		// Maintains farmland tag (`#minecraft:maintains_farmland`).
		if IsFenceGateBlock(st) {
			flags |= ffMaintainsFarmland
		}
		if isSoilOrFarmland(st) {
			flags |= ffIsSoilOrFarmland
		}

		// Valid stem fruit floor (`#minecraft:supports_stem_fruit`).
		switch name {
		case "minecraft:farmland", "minecraft:dirt", "minecraft:coarse_dirt",
			"minecraft:rooted_dirt", "minecraft:podzol", "minecraft:mycelium",
			"minecraft:grass_block", "minecraft:moss_block", "minecraft:pale_moss_block",
			"minecraft:mud", "minecraft:muddy_mangrove_roots":
			flags |= ffValidStemFruitFloor
		}

		// Logs/stems, jungle logs, sapling flowers, mushroom soil, sand.
		if strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_wood") ||
			strings.HasSuffix(name, "_hyphae") {
			flags |= ffIsLogOrStem
		}
		switch name {
		case "minecraft:crimson_stem", "minecraft:stripped_crimson_stem",
			"minecraft:warped_stem", "minecraft:stripped_warped_stem",
			"minecraft:mangrove_roots":
			flags |= ffIsLogOrStem
		}
		switch name {
		case "minecraft:jungle_log", "minecraft:stripped_jungle_log",
			"minecraft:jungle_wood", "minecraft:stripped_jungle_wood":
			flags |= ffIsJungleLog
		}
		if strings.HasSuffix(name, "_tulip") {
			flags |= ffIsSaplingFlower
		}
		switch name {
		case "minecraft:dandelion", "minecraft:poppy", "minecraft:blue_orchid",
			"minecraft:allium", "minecraft:azure_bluet", "minecraft:oxeye_daisy",
			"minecraft:cornflower", "minecraft:lily_of_the_valley", "minecraft:wither_rose",
			"minecraft:torchflower", "minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
			"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
			"minecraft:pitcher_plant", "minecraft:pink_petals", "minecraft:wildflowers",
			"minecraft:flowering_azalea", "minecraft:flowering_azalea_leaves",
			"minecraft:mangrove_propagule", "minecraft:cherry_leaves":
			flags |= ffIsSaplingFlower
		}
		switch name {
		case "minecraft:mycelium", "minecraft:podzol", "minecraft:crimson_nylium", "minecraft:warped_nylium":
			flags |= ffMushroomLightOverride
		}
		switch name {
		case "minecraft:soul_sand":
			flags |= ffIsSoulSand
		case "minecraft:sand", "minecraft:red_sand":
			flags |= ffIsSandOrRedSand
		case "minecraft:grass_block", "minecraft:dirt":
			flags |= ffIsGrassOrDirt
		case "minecraft:kelp", "minecraft:kelp_plant":
			flags |= ffIsKelpOrPlant
		case "minecraft:big_dripleaf", "minecraft:big_dripleaf_stem":
			flags |= ffIsBigDripleafOrStem
		case "minecraft:beehive", "minecraft:bee_nest":
			flags |= ffIsBeehiveOrNest
			if lvl, err := strconv.Atoi(props["honey_level"]); err == nil && lvl >= 0 && lvl <= BeehiveMaxHoneyLevel {
				val = uint8(lvl)
			} else {
				val = 0xFF
			}
		}

		// Per-block random-tick dispatch, bonemeal, farmer, and single-step transition.
		switch name {
		case "minecraft:wheat":
			dispatch = rtTickableBit | rtWheat
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 7 {
					stateCropAges[rtWheat][age] = st
				}
				if age < 7 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				} else {
					flags |= ffIsMatureFarmerCrop
				}
			}
		case "minecraft:carrots":
			dispatch = rtTickableBit | rtCarrots
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 7 {
					stateCropAges[rtCarrots][age] = st
				}
				if age < 7 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				} else {
					flags |= ffIsMatureFarmerCrop
				}
			}
		case "minecraft:potatoes":
			dispatch = rtTickableBit | rtPotatoes
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 7 {
					stateCropAges[rtPotatoes][age] = st
				}
				if age < 7 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				} else {
					flags |= ffIsMatureFarmerCrop
				}
			}
		case "minecraft:beetroots":
			dispatch = rtTickableBit | rtBeetroots
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 3 {
					stateCropAges[rtBeetroots][age] = st
				}
				if age < 3 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				} else {
					flags |= ffIsMatureFarmerCrop
				}
			}
		case "minecraft:torchflower_crop":
			dispatch = rtTickableBit | rtTorchflowerCrop
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age <= 1 {
					flags |= ffCanBoneMeal
				}
				if age <= 0 {
					nextSt, _ = withStateProperty(st, "age", "1")
				} else {
					nextSt = stateTorchflower
				}
			}
		case "minecraft:pitcher_crop":
			dispatch = rtPitcherCrop
			flags |= ffMaintainsFarmland
			if props["half"] == "lower" {
				flags |= ffPitcherLower
			}
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 4 {
					flags |= ffCanBoneMeal
					if props["half"] == "lower" {
						dispatch |= rtTickableBit
					}
				}
			}
		case "minecraft:melon_stem":
			dispatch = rtTickableBit | rtMelonStem
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 7 {
					stateCropAges[rtMelonStem][age] = st
				}
				if age < 7 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:pumpkin_stem":
			dispatch = rtTickableBit | rtPumpkinStem
			flags |= ffMaintainsFarmland
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age >= 0 && age <= 7 {
					stateCropAges[rtPumpkinStem][age] = st
				}
				if age < 7 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:attached_pumpkin_stem", "minecraft:attached_melon_stem",
			"minecraft:torchflower", "minecraft:moving_piston":
			flags |= ffMaintainsFarmland
		case "minecraft:nether_wart":
			dispatch = rtTickableBit | rtNetherWart
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 3 {
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:cocoa":
			dispatch = rtTickableBit | rtCocoa
			aux = 0xFF
			switch props["facing"] {
			case "north":
				aux = 0
			case "south":
				aux = 1
			case "west":
				aux = 2
			case "east":
				aux = 3
			}
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 2 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:sweet_berry_bush":
			dispatch = rtTickableBit | rtSweetBerryBush
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 3 {
					flags |= ffCanBoneMeal
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:farmland":
			dispatch = rtTickableBit | rtFarmland
			if m, err := strconv.Atoi(props["moisture"]); err == nil {
				val = uint8(m)
				if m > 0 && m < 8 {
					nextSt = stateFarmlandMoisture[m-1]
				}
			}
		case "minecraft:sugar_cane":
			dispatch = rtTickableBit | rtSugarCane
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 15 {
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:cactus":
			dispatch = rtTickableBit | rtCactus
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 15 {
					nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
				}
			}
		case "minecraft:bamboo_sapling":
			dispatch = rtTickableBit | rtBambooSapling
			flags |= ffCanBoneMeal
		case "minecraft:bamboo":
			dispatch = rtTickableBit | rtBamboo
			flags |= ffCanBoneMeal
			if props["stage"] != "0" {
				val = 1
			}
		case "minecraft:kelp":
			dispatch = rtTickableBit | rtKelp
			flags |= ffCanBoneMeal
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < 25 {
					nextSt = stateKelpAge[age+1]
				}
			}
		case "minecraft:brown_mushroom", "minecraft:red_mushroom":
			dispatch = rtTickableBit | rtMushroom
			flags |= ffCanBoneMeal
		case "minecraft:open_eyeblossom":
			dispatch = rtTickableBit | rtEyeblossom
			aux = eyeblossomFlagOpen
			nextSt = closedEye
		case "minecraft:closed_eyeblossom":
			dispatch = rtTickableBit | rtEyeblossom
			aux = 0
			nextSt = openEye
		case "minecraft:potted_open_eyeblossom":
			dispatch = rtTickableBit | rtEyeblossom
			aux = eyeblossomFlagOpen | eyeblossomFlagPotted
			nextSt = pottedClosedEye
		case "minecraft:potted_closed_eyeblossom":
			dispatch = rtTickableBit | rtEyeblossom
			aux = eyeblossomFlagPotted
			nextSt = pottedOpenEye
		case "minecraft:grass_block":
			dispatch = rtTickableBit | rtGrassBlock
			flags |= ffCanBoneMeal
		case "minecraft:mycelium":
			dispatch = rtTickableBit | rtMycelium
		case "minecraft:crimson_nylium", "minecraft:warped_nylium":
			dispatch = rtTickableBit | rtNylium
			flags |= ffCanBoneMeal
		case "minecraft:vine":
			dispatch = rtTickableBit | rtVines
		case "minecraft:cave_vines":
			dispatch = rtTickableBit | rtVines
			if !CaveVinesHasBerries(st) {
				flags |= ffCanBoneMeal
			}
		case "minecraft:cave_vines_plant":
			if !CaveVinesHasBerries(st) {
				flags |= ffCanBoneMeal
			}
		case "minecraft:weeping_vines", "minecraft:twisting_vines":
			dispatch = rtTickableBit | rtVines
			flags |= ffCanBoneMeal
		case "minecraft:azalea", "minecraft:flowering_azalea":
			dispatch = rtTickableBit | rtSapling
			flags |= ffCanBoneMeal
		case "minecraft:mangrove_propagule":
			dispatch = rtTickableBit | rtSapling
			if props["hanging"] == "true" {
				flags |= ffMangroveHanging
				if age, err := strconv.Atoi(props["age"]); err == nil {
					val = uint8(age)
					if age < 4 {
						flags |= ffCanBoneMeal
						nextSt, _ = withStateProperty(st, "age", strconv.Itoa(age+1))
					}
				}
			} else {
				flags |= ffCanBoneMeal
				if props["stage"] == "0" {
					nextSt, _ = withStateProperty(st, "stage", "1")
				}
			}
		case "minecraft:pointed_dripstone":
			dispatch = rtTickableBit | rtPointedDripstone
		case "minecraft:budding_amethyst":
			dispatch = rtTickableBit | rtBuddingAmethyst
		case "minecraft:chorus_flower":
			dispatch = rtChorusFlower
			if age, err := strconv.Atoi(props["age"]); err == nil {
				val = uint8(age)
				if age < ChorusFlowerMaxAge {
					dispatch |= rtTickableBit
				}
			} else {
				// Mirrors ChorusFlowerAge returning (0, true) when property missing.
				dispatch |= rtTickableBit
			}
		case "minecraft:turtle_egg":
			dispatch = rtTickableBit | rtTurtleEgg
		case "minecraft:snow":
			dispatch = rtTickableBit | rtSnow
		case "minecraft:ice":
			dispatch = rtTickableBit | rtIce
		case "minecraft:frosted_ice":
			dispatch = rtTickableBit | rtFrostedIce
		case "minecraft:lava":
			dispatch = rtTickableBit | rtLava
		case "minecraft:daylight_detector":
			flags |= ffIsDaylightDetector
		case "minecraft:moss_block", "minecraft:pale_moss_block",
			"minecraft:netherrack", "minecraft:rooted_dirt",
			"minecraft:crimson_fungus", "minecraft:warped_fungus",
			"minecraft:glow_lichen", "minecraft:pale_hanging_moss",
			"minecraft:weeping_vines_plant", "minecraft:twisting_vines_plant",
			"minecraft:kelp_plant",
			"minecraft:short_grass", "minecraft:fern",
			"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush",
			"minecraft:seagrass",
			"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
			"minecraft:small_dripleaf", "minecraft:big_dripleaf", "minecraft:big_dripleaf_stem":
			flags |= ffCanBoneMeal
		case "minecraft:pink_petals", "minecraft:wildflowers":
			flags |= ffCanBoneMeal
			if amt, err := strconv.Atoi(props["flower_amount"]); err == nil {
				val = uint8(amt)
				if amt < 4 {
					nextSt, _ = withStateProperty(st, "flower_amount", strconv.Itoa(amt+1))
				}
			}
		case "minecraft:sea_pickle":
			if props["waterlogged"] == "true" {
				flags |= ffCanBoneMeal
			}
			if cnt, err := strconv.Atoi(props["pickles"]); err == nil {
				val = uint8(cnt)
				if cnt < 4 {
					nextSt, _ = withStateProperty(st, "pickles", strconv.Itoa(cnt+1))
				}
			}
		default:
			if strings.HasSuffix(name, "_sapling") {
				dispatch = rtTickableBit | rtSapling
				flags |= ffCanBoneMeal | ffIsSaplingSuffix
				if props["stage"] == "0" {
					nextSt, _ = withStateProperty(st, "stage", "1")
				}
			} else if strings.HasSuffix(name, "_leaves") {
				dispatch = rtLeaves
				if name == "minecraft:mangrove_leaves" {
					flags |= ffCanBoneMeal
				}
				pers := props["persistent"] == "true"
				wl := props["waterlogged"] == "true"
				if pers {
					flags |= ffLeafPersistent
				}
				if wl {
					flags |= ffLeafWaterlogged
				}
				if props["persistent"] == "false" && props["distance"] == "7" {
					dispatch |= rtTickableBit
				}
				if d, err := strconv.Atoi(props["distance"]); err == nil && d >= 1 && d <= 7 {
					val = uint8(d)
					if len(props) == 3 {
						key := leafVariantKey{name: name, persistent: pers, waterlogged: wl}
						vIdx, ok := leafVariants[key]
						if !ok && int(nextLeafVariant) < len(farmingLeafDistState) {
							vIdx = nextLeafVariant
							nextLeafVariant++
							leafVariants[key] = vIdx
						}
						if vIdx != 0 {
							aux = vIdx
							farmingLeafDistState[vIdx][d] = st
						}
					}
				}
			} else if fam, stage, waxed, ok := ClassifyCopperBlockName(name); ok {
				if !waxed && stage < CopperStageOxidized {
					dispatch = rtCopper
					if !(fam.Kind == "copper_door" && props["half"] == "upper") &&
						!(fam.Kind == "copper_chest" && props["type"] == "right") {
						dispatch |= rtTickableBit
					}
				}
			}
		}

		farmingRTDispatch[id] = dispatch
		farmingFlags[id] = flags
		farmingVal[id] = val
		farmingAux[id] = aux
		farmingNextState[id] = nextSt
	}
}

// ---------------------------------------------------------------------------
// Fast Pooled Per-Chunk PRNG, Chunk-Entry Buffers & Tickable Section Cache
// ---------------------------------------------------------------------------

// xoshiro256Source implements rand.Source and rand.Source64 using xoshiro256**
// seeded with SplitMix64 (matching vanilla Minecraft 1.18+ XoroshiroRandomSource
// quality). Seeding takes ~4ns and state is 32 bytes, eliminating Go's 5KB
// lagged-Fibonacci math/rand.NewSource allocation and 607-step Seed loop on
// every chunk tick.
type xoshiro256Source struct {
	s [4]uint64
}

func (x *xoshiro256Source) Seed(seed int64) {
	z := uint64(seed)
	for i := 0; i < 4; i++ {
		z += 0x9e3779b97f4a7c15
		v := z
		v = (v ^ (v >> 30)) * 0xbf58476d1ce4e5b9
		v = (v ^ (v >> 27)) * 0x94d049bb133111eb
		x.s[i] = v ^ (v >> 31)
	}
}

func (x *xoshiro256Source) Uint64() uint64 {
	res := bits.RotateLeft64(x.s[1]*5, 7) * 9
	t := x.s[1] << 17
	x.s[2] ^= x.s[0]
	x.s[3] ^= x.s[1]
	x.s[1] ^= x.s[2]
	x.s[0] ^= x.s[3]
	x.s[2] ^= t
	x.s[3] = bits.RotateLeft64(x.s[3], 45)
	return res
}

func (x *xoshiro256Source) Int63() int64 {
	return int64(x.Uint64() >> 1)
}

type pooledFastRNG struct {
	src xoshiro256Source
	rng *rand.Rand
}

var fastFarmingRNGPool = sync.Pool{
	New: func() any {
		p := &pooledFastRNG{}
		p.rng = rand.New(&p.src)
		return p
	},
}

func acquireFastFarmingRNG(seed int64) *pooledFastRNG {
	p := fastFarmingRNGPool.Get().(*pooledFastRNG)
	p.rng.Seed(seed)
	return p
}

func releaseFastFarmingRNG(p *pooledFastRNG) {
	fastFarmingRNGPool.Put(p)
}

type loadedChunkEntry struct {
	sortKey uint64
	ch      *Chunk
}

func chunkSortKey(cx, cz int32) uint64 {
	return (uint64(uint32(cx)^0x80000000) << 32) | uint64(uint32(cz)^0x80000000)
}

var loadedChunkEntriesPool = sync.Pool{
	New: func() any {
		s := make([]loadedChunkEntry, 0, 256)
		return &s
	},
}

type chunkTickableMaskEntry struct {
	ch   *Chunk
	rev  uint64
	mask uint32
}

// ---------------------------------------------------------------------------
// Per-Cache Farming State
// ---------------------------------------------------------------------------

// HatchedTurtleEgg records a minecraft:turtle_egg block that finished hatching
// during random ticking, along with the number of baby turtles (1..4) to spawn.
type HatchedTurtleEgg struct {
	Pos    BlockPos
	Babies int
}

type cacheFarmingState struct {
	randomTickSpeed atomic.Int32
	isNight         atomic.Bool
	dayTime         atomic.Int64
	mu              sync.Mutex
	rng             *rand.Rand

	hatchedEggsMu sync.Mutex
	hatchedEggs   []HatchedTurtleEgg

	maskMu        sync.RWMutex
	chunkMasks    map[[2]int32]chunkTickableMaskEntry
	daylightMasks map[[2]int32]chunkTickableMaskEntry
}

func (fs *cacheFarmingState) nextSeed() int64 {
	fs.mu.Lock()
	seed := fs.rng.Int63()
	fs.mu.Unlock()
	return seed
}

// tickableSectionMask returns a bitmask of sections in ch that contain at least
// one random-tickable block (mirroring vanilla LevelChunkSection.isRandomlyTicking).
// The mask is cached by (*Chunk, ch.revision) so unchanged chunks skip scanning
// underground stone/deepslate/air sections completely.
func (fs *cacheFarmingState) tickableSectionMask(ch *Chunk) uint32 {
	key := [2]int32{ch.X, ch.Z}
	curRev := ch.revision.Load()

	fs.maskMu.RLock()
	if entry, ok := fs.chunkMasks[key]; ok && entry.ch == ch && entry.rev == curRev {
		fs.maskMu.RUnlock()
		return entry.mask
	}
	fs.maskMu.RUnlock()

	startSec, endSec := ch.sectionBounds()
	var mask uint32
	ch.mu.RLock()
	rev := ch.revision.Load()
	for si := startSec; si < endSec; si++ {
		sec := ch.sections[si]
		if sec == nil {
			continue
		}
		for idx := 0; idx < sectionVol; idx += 4 {
			if (farmingRTDispatch[sec[idx]]|farmingRTDispatch[sec[idx+1]]|
				farmingRTDispatch[sec[idx+2]]|farmingRTDispatch[sec[idx+3]])&rtTickableBit != 0 {
				mask |= 1 << uint(si)
				break
			}
		}
	}
	ch.mu.RUnlock()

	fs.maskMu.Lock()
	if fs.chunkMasks == nil {
		fs.chunkMasks = make(map[[2]int32]chunkTickableMaskEntry, 64)
	}
	fs.chunkMasks[key] = chunkTickableMaskEntry{ch: ch, rev: rev, mask: mask}
	fs.maskMu.Unlock()
	return mask
}

var (
	cacheFarmingStates sync.Map // map[*Cache]*cacheFarmingState

	farmingFeatureSetOnce sync.Once
	farmingFeatureSet     *worldgen.FeatureSet
)

func init() {
	registerCacheCleanup(func(c *Cache) {
		cacheFarmingStates.Delete(c)
	})
}

func loadFarmingFeatureSet() *worldgen.FeatureSet {
	farmingFeatureSetOnce.Do(func() {
		farmingFeatureSet, _ = worldgen.LoadFeatureSet()
	})
	return farmingFeatureSet
}

func (c *Cache) farmingState() *cacheFarmingState {
	if s, ok := cacheFarmingStates.Load(c); ok {
		return s.(*cacheFarmingState)
	}
	created := &cacheFarmingState{
		rng: rand.New(rand.NewSource(0x5DEECE66D)),
	}
	created.randomTickSpeed.Store(DefaultRandomTickSpeed)
	actual, _ := cacheFarmingStates.LoadOrStore(c, created)
	return actual.(*cacheFarmingState)
}

// RandomTickSpeed returns the configured randomTickSpeed for this world cache
// (default 3). A value <= 0 disables random block ticking.
func (c *Cache) RandomTickSpeed() int {
	return int(c.farmingState().randomTickSpeed.Load())
}

// SetRandomTickSpeed sets the number of random block picks per non-empty
// 16x16x16 section per tick (gamerule randomTickSpeed). Negative values are
// clamped to 0.
func (c *Cache) SetRandomTickSpeed(speed int) {
	if speed < 0 {
		speed = 0
	}
	c.farmingState().randomTickSpeed.Store(int32(speed))
}

// SetRandomTickSeed resets the deterministic PRNG used by random ticks on this
// Cache (useful for deterministic unit tests).
func (c *Cache) SetRandomTickSeed(seed int64) {
	fs := c.farmingState()
	fs.mu.Lock()
	fs.rng = rand.New(rand.NewSource(seed))
	fs.mu.Unlock()
}

// DayTimeIsNight reports whether the Cache's configured day/night state is
// currently night (used for open_eyeblossom / closed_eyeblossom state changes).
func (c *Cache) DayTimeIsNight() bool {
	if c == nil {
		return false
	}
	return c.farmingState().isNight.Load()
}

// SetDayTimeIsNight configures whether the Cache's day/night state is currently
// night (used by open_eyeblossom / closed_eyeblossom random ticks and scheduled
// cascade ticks).
func (c *Cache) SetDayTimeIsNight(isNight bool) {
	if c == nil {
		return
	}
	c.farmingState().isNight.Store(isNight)
}

// DayTime returns the world dayTime ticks currently synchronized to this Cache
// (used by turtle_egg random-tick hatching).
func (c *Cache) DayTime() int64 {
	if c == nil {
		return 0
	}
	return c.farmingState().dayTime.Load()
}

// SetDayTime configures the world dayTime ticks on this Cache (used by
// turtle_egg random-tick hatching).
func (c *Cache) SetDayTime(dayTime int64) {
	if c == nil {
		return
	}
	c.farmingState().dayTime.Store(dayTime)
}

func (c *Cache) recordHatchedTurtleEgg(pos BlockPos, babies int) {
	if c == nil || babies <= 0 {
		return
	}
	fs := c.farmingState()
	fs.hatchedEggsMu.Lock()
	fs.hatchedEggs = append(fs.hatchedEggs, HatchedTurtleEgg{Pos: pos, Babies: babies})
	fs.hatchedEggsMu.Unlock()
}

// DrainHatchedTurtleEggs atomically removes and returns all turtle eggs that
// hatched during recent random ticks on c so the server can spawn baby turtles.
func (c *Cache) DrainHatchedTurtleEggs() []HatchedTurtleEgg {
	if c == nil {
		return nil
	}
	fs := c.farmingState()
	fs.hatchedEggsMu.Lock()
	if len(fs.hatchedEggs) == 0 {
		fs.hatchedEggsMu.Unlock()
		return nil
	}
	out := fs.hatchedEggs
	fs.hatchedEggs = nil
	fs.hatchedEggsMu.Unlock()
	return out
}

// AppendLoadedChunkCoords appends the (cx, cz) coordinates of all currently
// loaded chunks in c to dst without triggering any chunk generation or disk loads.
func (c *Cache) AppendLoadedChunkCoords(dst [][2]int32) [][2]int32 {
	if c == nil {
		return dst
	}
	c.mu.RLock()
	if cap(dst)-len(dst) < len(c.chunks) {
		next := make([][2]int32, len(dst), len(dst)+len(c.chunks))
		copy(next, dst)
		dst = next
	}
	for k, ch := range c.chunks {
		if ch != nil {
			dst = append(dst, k)
		}
	}
	c.mu.RUnlock()
	return dst
}

// BiomeNameAt returns the registry name (e.g. "minecraft:plains") of the biome
// at world coordinates (x, y, z), defaulting to "minecraft:plains" if unavailable.
func (c *Cache) BiomeNameAt(x, y, z int) string {
	if c == nil || !c.inYBounds(y) {
		return "minecraft:plains"
	}
	ch := c.farmingChunkAt(int32(x>>4), int32(z>>4))
	if ch == nil {
		return "minecraft:plains"
	}
	if name := biomeNameByID(ch.GetBiome(x, y, z)); name != "" {
		return name
	}
	return "minecraft:plains"
}

func (fs *cacheFarmingState) daylightSectionMask(ch *Chunk) uint32 {
	key := [2]int32{ch.X, ch.Z}
	curRev := ch.revision.Load()

	fs.maskMu.RLock()
	if entry, ok := fs.daylightMasks[key]; ok && entry.ch == ch && entry.rev == curRev {
		fs.maskMu.RUnlock()
		return entry.mask
	}
	fs.maskMu.RUnlock()

	startSec, endSec := ch.sectionBounds()
	var mask uint32
	ch.mu.RLock()
	rev := ch.revision.Load()
	for si := startSec; si < endSec; si++ {
		sec := ch.sections[si]
		if sec == nil {
			continue
		}
		for idx := 0; idx < sectionVol; idx += 4 {
			if (farmingFlags[sec[idx]]|farmingFlags[sec[idx+1]]|
				farmingFlags[sec[idx+2]]|farmingFlags[sec[idx+3]])&ffIsDaylightDetector != 0 {
				mask |= 1 << uint(si)
				break
			}
		}
	}
	ch.mu.RUnlock()

	fs.maskMu.Lock()
	if fs.daylightMasks == nil {
		fs.daylightMasks = make(map[[2]int32]chunkTickableMaskEntry, 64)
	}
	fs.daylightMasks[key] = chunkTickableMaskEntry{ch: ch, rev: rev, mask: mask}
	fs.maskMu.Unlock()
	return mask
}

// UpdateLoadedDaylightDetectors recalculates all `minecraft:daylight_detector`
// blocks across currently loaded chunks in c for the given sky time and weather.
// Chunks without daylight detectors are skipped in O(1) via revision-cached masks.
func (c *Cache) UpdateLoadedDaylightDetectors(timeOfDay int64, isRaining, isThundering bool) BlockUpdateResult {
	var total BlockUpdateResult
	if c == nil || !c.DimensionType().HasSkylight {
		return total
	}
	ensureFarmingTables()
	fs := c.farmingState()

	entriesPtr := loadedChunkEntriesPool.Get().(*[]loadedChunkEntry)
	entries := (*entriesPtr)[:0]
	c.mu.RLock()
	if cap(entries) < len(c.chunks) {
		entries = make([]loadedChunkEntry, 0, len(c.chunks))
	}
	for k, ch := range c.chunks {
		if ch != nil {
			entries = append(entries, loadedChunkEntry{sortKey: chunkSortKey(k[0], k[1]), ch: ch})
		}
	}
	c.mu.RUnlock()

	var posBuf [16]BlockPos
	positions := posBuf[:0]
	for i := range entries {
		ch := entries[i].ch
		entries[i].ch = nil
		mask := fs.daylightSectionMask(ch)
		if mask == 0 {
			continue
		}
		positions = positions[:0]
		baseX, baseZ := int(ch.X)*16, int(ch.Z)*16
		ch.mu.RLock()
		for m := mask; m != 0; m &= m - 1 {
			si := bits.TrailingZeros32(m)
			sec := ch.sections[si]
			if sec == nil {
				continue
			}
			baseY := MinY + si*16
			for packed := 0; packed < sectionVol; packed++ {
				st := sec[packed]
				if st != StateAir && farmingFlags[st]&ffIsDaylightDetector != 0 {
					lx := packed & 15
					lz := (packed >> 4) & 15
					ly := (packed >> 8) & 15
					positions = append(positions, BlockPos{X: baseX + lx, Y: baseY + ly, Z: baseZ + lz})
				}
			}
		}
		ch.mu.RUnlock()
		for _, pos := range positions {
			_, sub := c.UpdateDaylightDetectorAt(pos.X, pos.Y, pos.Z, timeOfDay, isRaining, isThundering)
			total.merge(sub)
		}
	}

	fs.maskMu.RLock()
	staleDaylight := len(fs.daylightMasks) > len(entries)*2+64
	fs.maskMu.RUnlock()
	if staleDaylight {
		fs.maskMu.Lock()
		if len(fs.daylightMasks) > len(entries)*2+64 {
			clear(fs.daylightMasks)
		}
		fs.maskMu.Unlock()
	}

	*entriesPtr = entries[:0]
	loadedChunkEntriesPool.Put(entriesPtr)
	return total
}

// farmingChunkAt returns the chunk at (cx, cz) using a read-lock fast path for
// already-loaded chunks (matching Cache.GetBlock) and falling back to chunkAt
// only on cache miss.
func (c *Cache) farmingChunkAt(cx, cz int32) *Chunk {
	key := [2]int32{cx, cz}
	c.mu.RLock()
	ch := c.chunks[key]
	if ch != nil {
		if c.maxChunks > 0 {
			c.markReadLocked(key)
		}
		c.mu.RUnlock()
		return ch
	}
	c.mu.RUnlock()
	return c.chunkAt(cx, cz)
}

// IsRandomTickableBlock reports whether state participates in vanilla random
// ticks (crops, stems, farmland, saplings, sugar cane, cactus, bamboo, kelp,
// nether wart, cocoa, sweet berry bush, grass block, mycelium, non-persistent
// leaves).
func IsRandomTickableBlock(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return farmingRTDispatch[state]&rtTickableBit != 0
}

// RawBrightnessAt returns the effective light level (max of sky light and block
// light, 0..15) at world coordinates (x, y, z). If the chunk's light nibbles
// have already been computed, it reads them directly; otherwise it computes sky
// visibility and nearby block emission on the fly.
func (c *Cache) RawBrightnessAt(x, y, z int) int {
	return c.rawBrightnessAtWithChunk(nil, x, y, z)
}

func (c *Cache) rawBrightnessAtWithChunk(ch *Chunk, x, y, z int) int {
	minY, maxY := c.yBounds()
	if y < minY {
		return 0
	}
	if y >= maxY {
		return 15
	}
	cx, cz := int32(x>>4), int32(z>>4)
	if ch == nil || ch.X != cx || ch.Z != cz {
		ch = c.farmingChunkAt(cx, cz)
		if ch == nil {
			return 15
		}
	}
	lx, lz := x&15, z&15
	ch.mu.RLock()
	if ch.lightReady {
		sky := ch.getLight(false, lx, y, lz)
		blk := ch.getLight(true, lx, y, lz)
		ch.mu.RUnlock()
		if sky > blk {
			return int(sky)
		}
		return int(blk)
	}
	ch.mu.RUnlock()
	return c.rawBrightnessUnlitFallback(ch, x, y, z, minY, maxY)
}

func (c *Cache) rawBrightnessUnlitFallback(ch *Chunk, x, y, z, minY, maxY int) int {
	lx, lz := x&15, z&15
	ch.mu.RLock()
	if ch.lightReady {
		sky := ch.getLight(false, lx, y, lz)
		blk := ch.getLight(true, lx, y, lz)
		ch.mu.RUnlock()
		if sky > blk {
			return int(sky)
		}
		return int(blk)
	}
	// Fallback when chunk lighting has not been materialized yet: check sky
	// column exposure and nearby light-emitting blocks under a single lock.
	best := int(lightEmission(ch.getBlock(lx, y, lz)))
	if !ch.noSkylight {
		skyOpen := true
		startSec, endSec := ch.sectionBounds()
		si := (y - MinY) >> 4
		if si < startSec {
			si = startSec
		}
		colOff := lz<<4 | lx
		for ; si < endSec; si++ {
			sec := ch.sections[si]
			if sec == nil {
				continue
			}
			secBaseY := MinY + si*16
			lyStart := 0
			if secBaseY < y {
				lyStart = y - secBaseY
			}
			lyEnd := 16
			if secBaseY+16 > maxY {
				lyEnd = maxY - secBaseY
			}
			for ly := lyStart; ly < lyEnd; ly++ {
				st := sec[ly<<8|colOff]
				if st != StateAir && lightOpacity(st) > 0 {
					skyOpen = false
					break
				}
			}
			if !skyOpen {
				break
			}
		}
		if skyOpen {
			ch.mu.RUnlock()
			return 15
		}
	}
	ch.mu.RUnlock()

	return c.rawBrightnessBlockEmissionFallback(ch, x, y, z, minY, maxY, best)
}

func (c *Cache) rawBrightnessBlockEmissionFallback(centerCh *Chunk, x, y, z, minY, maxY, best int) int {
	if best >= 14 {
		return best
	}
	y0 := y - 8
	if y0 < minY {
		y0 = minY
	}
	y1 := y + 8
	if y1 >= maxY {
		y1 = maxY - 1
	}
	if y0 > y1 {
		return best
	}

	minX, maxX := x-8, x+8
	minZ, maxZ := z-8, z+8
	cx0, cx1 := int32(minX>>4), int32(maxX>>4)
	cz0, cz1 := int32(minZ>>4), int32(maxZ>>4)

	for cx := cx0; cx <= cx1; cx++ {
		baseX := int(cx) * 16
		lx0 := minX - baseX
		if lx0 < 0 {
			lx0 = 0
		}
		lx1 := maxX - baseX
		if lx1 > 15 {
			lx1 = 15
		}
		for cz := cz0; cz <= cz1; cz++ {
			baseZ := int(cz) * 16
			lz0 := minZ - baseZ
			if lz0 < 0 {
				lz0 = 0
			}
			lz1 := maxZ - baseZ
			if lz1 > 15 {
				lz1 = 15
			}
			ch := centerCh
			if ch == nil || ch.X != cx || ch.Z != cz {
				ch = c.farmingChunkAt(cx, cz)
				if ch == nil {
					continue
				}
			}
			ch.mu.RLock()
			startSec, endSec := ch.sectionBounds()
			si0 := (y0 - MinY) >> 4
			if si0 < startSec {
				si0 = startSec
			}
			si1 := (y1 - MinY) >> 4
			if si1 >= endSec {
				si1 = endSec - 1
			}
			for si := si0; si <= si1; si++ {
				sec := ch.sections[si]
				if sec == nil {
					continue
				}
				secBaseY := MinY + si*16
				ly0 := y0 - secBaseY
				if ly0 < 0 {
					ly0 = 0
				}
				ly1 := y1 - secBaseY
				if ly1 > 15 {
					ly1 = 15
				}
				for ly := ly0; ly <= ly1; ly++ {
					ady := absInt((secBaseY + ly) - y)
					if 15-ady <= best {
						continue
					}
					yOff := ly << 8
					for lz := lz0; lz <= lz1; lz++ {
						adyz := ady + absInt((baseZ+lz)-z)
						if 15-adyz <= best {
							continue
						}
						rowOff := yOff | (lz << 4)
						for lx := lx0; lx <= lx1; lx++ {
							dist := adyz + absInt((baseX+lx)-x)
							if dist == 0 || dist >= 15 || 15-dist <= best {
								continue
							}
							st := sec[rowOff|lx]
							if st == StateAir {
								continue
							}
							if em := int(lightEmission(st)); em-dist > best {
								best = em - dist
							}
						}
					}
				}
			}
			ch.mu.RUnlock()
			if best >= 14 {
				return best
			}
		}
	}
	return best
}

// RandomTickLoadedChunks runs one game tick of random block updates across all
// currently loaded chunks in the Cache using the Cache's configured
// randomTickSpeed.
func (c *Cache) RandomTickLoadedChunks() BlockUpdateResult {
	fs := c.farmingState()
	speed := int(fs.randomTickSpeed.Load())
	if speed <= 0 {
		return BlockUpdateResult{}
	}

	entriesPtr := loadedChunkEntriesPool.Get().(*[]loadedChunkEntry)
	entries := (*entriesPtr)[:0]

	c.mu.RLock()
	if cap(entries) < len(c.chunks) {
		entries = make([]loadedChunkEntry, 0, len(c.chunks))
	}
	for k, ch := range c.chunks {
		if ch != nil {
			entries = append(entries, loadedChunkEntry{sortKey: chunkSortKey(k[0], k[1]), ch: ch})
		}
	}
	c.mu.RUnlock()

	slices.SortFunc(entries, func(a, b loadedChunkEntry) int {
		if a.sortKey < b.sortKey {
			return -1
		}
		if a.sortKey > b.sortKey {
			return 1
		}
		return 0
	})

	ensureFarmingTables()
	prng := acquireFastFarmingRNG(0)

	var total BlockUpdateResult
	for i := range entries {
		ch := entries[i].ch
		entries[i].ch = nil // clear pointer before pooling
		mask := fs.tickableSectionMask(ch)
		if mask == 0 {
			continue
		}
		prng.rng.Seed(fs.nextSeed())
		c.randomTickChunkMasked(ch, mask, speed, prng.rng, &total)
	}

	releaseFastFarmingRNG(prng)

	// Periodically prune stale chunk mask entries if chunks were evicted.
	fs.maskMu.RLock()
	staleMasks := len(fs.chunkMasks) > len(entries)*2+64
	fs.maskMu.RUnlock()
	if staleMasks {
		fs.maskMu.Lock()
		if len(fs.chunkMasks) > len(entries)*2+64 {
			clear(fs.chunkMasks)
		}
		fs.maskMu.Unlock()
	}

	*entriesPtr = entries[:0]
	loadedChunkEntriesPool.Put(entriesPtr)
	return total
}

// RandomTickChunk performs vanilla section-based random ticking on chunk
// (cx, cz): for each non-empty 16x16x16 section, it picks randomTickSpeed
// random block coordinates and ticks any randomly tickable block it hits.
func (c *Cache) RandomTickChunk(cx, cz int32, randomTickSpeed int) BlockUpdateResult {
	var res BlockUpdateResult
	if randomTickSpeed <= 0 {
		return res
	}
	ch := c.farmingChunkAt(cx, cz)
	if ch == nil {
		return res
	}

	ensureFarmingTables()
	fs := c.farmingState()
	mask := fs.tickableSectionMask(ch)
	if mask == 0 {
		return res
	}

	prng := acquireFastFarmingRNG(fs.nextSeed())
	defer releaseFastFarmingRNG(prng)

	c.randomTickChunkMasked(ch, mask, randomTickSpeed, prng.rng, &res)
	return res
}

type randomTickPick struct {
	x, y, z int
	lx, lz  int
	state   uint16
}

func (c *Cache) randomTickChunkMasked(ch *Chunk, mask uint32, randomTickSpeed int, rng *rand.Rand, res *BlockUpdateResult) {
	var pickBuf [64]randomTickPick
	picks := pickBuf[:0]
	baseX, baseZ := int(ch.X)*16, int(ch.Z)*16

	ch.mu.RLock()
	for m := mask; m != 0; m &= m - 1 {
		si := bits.TrailingZeros32(m)
		sec := ch.sections[si]
		if sec == nil {
			continue
		}
		baseY := MinY + si*16
		for i := 0; i < randomTickSpeed; i++ {
			packed := rng.Intn(sectionVol)
			st := sec[packed]
			if st != StateAir && farmingRTDispatch[st]&rtTickableBit != 0 {
				lx := packed & 15
				lz := (packed >> 4) & 15
				ly := (packed >> 8) & 15
				picks = append(picks, randomTickPick{
					x:     baseX + lx,
					y:     baseY + ly,
					z:     baseZ + lz,
					lx:    lx,
					lz:    lz,
					state: st,
				})
			}
		}
	}
	ch.mu.RUnlock()

	for i := range picks {
		p := &picks[i]
		// Re-read current state in case an earlier pick or concurrent edit modified it.
		cur := ch.GetBlock(p.lx, p.y, p.lz)
		if cur != p.state {
			continue
		}
		c.randomTickBlockWithChunk(ch, p.x, p.y, p.z, cur, rng, res)
	}
}

// RandomTickBlockAt executes a single random tick on the block at (x, y, z)
// using the Cache's random tick PRNG.
func (c *Cache) RandomTickBlockAt(x, y, z int) BlockUpdateResult {
	prng := acquireFastFarmingRNG(c.farmingState().nextSeed())
	defer releaseFastFarmingRNG(prng)
	return c.RandomTickBlockWithRNG(x, y, z, prng.rng)
}

// RandomTickBlockWithRNG executes a single random tick on the block at
// (x, y, z) using the supplied PRNG.
func (c *Cache) RandomTickBlockWithRNG(x, y, z int, rng *rand.Rand) BlockUpdateResult {
	var res BlockUpdateResult
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return res
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	ch := c.farmingChunkAt(int32(x>>4), int32(z>>4))
	if ch == nil {
		return res
	}
	state := ch.GetBlock(x&15, y, z&15)
	if state == StateAir {
		return res
	}
	ensureFarmingTables()
	c.randomTickBlockWithChunk(ch, x, y, z, state, rng, &res)
	return res
}

func (c *Cache) randomTickBlock(x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if state == StateAir {
		return
	}
	ensureFarmingTables()
	c.randomTickBlockWithChunk(nil, x, y, z, state, rng, res)
}

func (c *Cache) randomTickBlockWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if int(state) >= totalBlockStates {
		return
	}
	kind := farmingRTDispatch[state] & rtKindMask
	if kind == rtNone {
		return
	}
	switch kind {
	case rtWheat, rtCarrots, rtPotatoes:
		c.randomTickStandardCropWithChunk(ch, x, y, z, state, kind, rng, res)
	case rtBeetroots:
		c.randomTickBeetrootWithChunk(ch, x, y, z, state, rng, res)
	case rtTorchflowerCrop:
		c.randomTickTorchflowerCropWithChunk(ch, x, y, z, state, rng, res)
	case rtPitcherCrop:
		c.randomTickPitcherCropWithChunk(ch, x, y, z, state, rng, res)
	case rtMelonStem, rtPumpkinStem:
		c.randomTickStemWithChunk(ch, x, y, z, state, kind, rng, res)
	case rtNetherWart:
		c.randomTickNetherWartWithChunk(ch, x, y, z, state, rng, res)
	case rtCocoa:
		c.randomTickCocoaWithChunk(ch, x, y, z, state, rng, res)
	case rtSweetBerryBush:
		c.randomTickSweetBerryBushWithChunk(ch, x, y, z, state, rng, res)
	case rtFarmland:
		c.randomTickFarmlandWithChunk(ch, x, y, z, state, res)
	case rtSugarCane:
		c.randomTickSugarCaneWithChunk(ch, x, y, z, state, res)
	case rtCactus:
		c.randomTickCactusWithChunk(ch, x, y, z, state, rng, res)
	case rtBambooSapling, rtBamboo:
		c.randomTickBambooWithChunk(ch, x, y, z, state, kind, rng, res)
	case rtKelp:
		c.randomTickKelpWithChunk(ch, x, y, z, state, rng, res)
	case rtMushroom:
		c.randomTickMushroomWithChunk(ch, x, y, z, state, rng, res)
	case rtEyeblossom:
		if farmingAux[state]&eyeblossomFlagPotted != 0 {
			if dim := c.FireDimension(); dim != DimensionNether && dim != DimensionEnd {
				if _, upd := c.RandomTickPottedEyeblossomAt(x, y, z, c.DayTimeIsNight()); len(upd.Changes) > 0 {
					res.merge(upd)
				}
			}
		} else {
			c.randomTickEyeblossom(x, y, z, state, c.DayTimeIsNight(), rng, res)
		}
	case rtGrassBlock, rtMycelium:
		c.randomTickSpreadingTurfWithChunk(ch, x, y, z, kind, rng, res)
	case rtNylium:
		c.RandomTickNyliumAt(x, y, z, res)
	case rtVines:
		_, upd := c.RandomTickVinesAndFloraAt(x, y, z, rng)
		res.merge(upd)
	case rtSapling:
		c.randomTickSaplingWithChunk(ch, x, y, z, state, rng, res)
	case rtPointedDripstone:
		c.randomTickPointedDripstone(x, y, z, state, rng, res)
	case rtBuddingAmethyst:
		c.randomTickBuddingAmethyst(x, y, z, rng, res)
	case rtChorusFlower:
		c.randomTickChorusFlower(x, y, z, state, rng, res)
	case rtTurtleEgg:
		_, babies, _, upd := c.RandomTickTurtleEggAt(x, y, z, c.DayTime(), rng)
		if babies > 0 {
			c.recordHatchedTurtleEgg(BlockPos{X: x, Y: y, Z: z}, babies)
		}
		res.merge(upd)
	case rtSnow:
		_, upd := c.RandomTickSnowLayerAt(x, y, z)
		res.merge(upd)
	case rtIce:
		_, upd := c.RandomTickIceAt(c.FireDimension(), x, y, z)
		res.merge(upd)
	case rtFrostedIce:
		_, upd := c.StepFrostedIceAt(c.FireDimension(), x, y, z, rng)
		res.merge(upd)
	case rtLeaves:
		c.randomTickLeavesWithChunk(ch, x, y, z, state, res)
	case rtCopper:
		_, upd, _ := c.TryOxidizeCopperOnRandomTick(x, y, z, rng)
		res.merge(upd)
	case rtLava:
		if c.DoFireTick() {
			_, upd := c.RandomTickLavaAt(x, y, z, rng)
			res.merge(upd)
		}
	}
}

// ---------------------------------------------------------------------------
// Farmland Hydration, Drying, Trampling & Hoe Tilling
// ---------------------------------------------------------------------------

// IsFarmlandHydrated reports whether farmland at (x, y, z) is within 4 blocks
// horizontally (dx in -4..4, dz in -4..4) and 0..1 blocks vertically (dy in 0..1)
// of water or a waterlogged block (FarmBlock.isNearWater).
func (c *Cache) IsFarmlandHydrated(x, y, z int) bool {
	return c.isFarmlandHydratedWithChunk(nil, x, y, z)
}

func (c *Cache) isFarmlandHydratedWithChunk(ch *Chunk, x, y, z int) bool {
	minY, maxY := c.yBounds()
	y0 := y
	y1 := y + 1
	if y0 < minY {
		y0 = minY
	}
	if y1 >= maxY {
		y1 = maxY - 1
	}
	if y0 > y1 {
		return false
	}
	ensureFarmingTables()

	minX, maxX := x-4, x+4
	minZ, maxZ := z-4, z+4
	cx0, cx1 := int32(minX>>4), int32(maxX>>4)
	cz0, cz1 := int32(minZ>>4), int32(maxZ>>4)

	for cx := cx0; cx <= cx1; cx++ {
		baseX := int(cx) * 16
		lx0 := minX - baseX
		if lx0 < 0 {
			lx0 = 0
		}
		lx1 := maxX - baseX
		if lx1 > 15 {
			lx1 = 15
		}
		for cz := cz0; cz <= cz1; cz++ {
			baseZ := int(cz) * 16
			lz0 := minZ - baseZ
			if lz0 < 0 {
				lz0 = 0
			}
			lz1 := maxZ - baseZ
			if lz1 > 15 {
				lz1 = 15
			}
			curCh := ch
			if curCh == nil || curCh.X != cx || curCh.Z != cz {
				curCh = c.farmingChunkAt(cx, cz)
				if curCh == nil {
					continue
				}
			}
			if chunkBoxHasWaterFluid(curCh, lx0, lx1, y0, y1, lz0, lz1) {
				return true
			}
		}
	}
	return false
}

func chunkBoxHasWaterFluid(ch *Chunk, lx0, lx1, y0, y1, lz0, lz1 int) bool {
	ch.mu.RLock()
	for ny := y0; ny <= y1; ny++ {
		si := (ny - MinY) >> 4
		if !ch.inSectionBounds(si) {
			continue
		}
		sec := ch.sections[si]
		if sec == nil {
			continue
		}
		yOff := (ny & 15) << 8
		for lz := lz0; lz <= lz1; lz++ {
			rowOff := yOff | (lz << 4)
			for lx := lx0; lx <= lx1; lx++ {
				st := sec[rowOff|lx]
				if st != StateAir && int(st) < totalBlockStates && farmingFlags[st]&ffHasWaterFluid != 0 {
					ch.mu.RUnlock()
					return true
				}
			}
		}
	}
	ch.mu.RUnlock()
	return false
}

// IsMaintainsFarmlandBlock reports whether state belongs to the vanilla 26.1.2
// `#minecraft:maintains_farmland` block tag (`pumpkin_stem`, `attached_pumpkin_stem`,
// `melon_stem`, `attached_melon_stem`, `beetroots`, `carrots`, `potatoes`,
// `torchflower_crop`, `torchflower`, `pitcher_crop`, `wheat`, `moving_piston`,
// and `#minecraft:fence_gates`).
func IsMaintainsFarmlandBlock(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffMaintainsFarmland != 0
}

// CanFarmlandSurviveAt mirrors vanilla 26.1.2 `FarmlandBlock.canSurvive`:
// returns `!aboveState.isSolid() || aboveState.is(BlockTags.MAINTAINS_FARMLAND)`.
func (c *Cache) CanFarmlandSurviveAt(x, y, z int) bool {
	if c == nil || y+1 >= c.maxY() {
		return true
	}
	above := c.GetBlock(x, y+1, z)
	return !isSolidState(above) || IsMaintainsFarmlandBlock(above)
}

// isUnderCrops reports whether the block at (x, y+1, z) belongs to
// `#minecraft:maintains_farmland`, preventing dry farmland (moisture == 0)
// from decaying back to dirt on randomTick.
func (c *Cache) isUnderCrops(x, y, z int) bool {
	if y+1 >= c.maxY() {
		return false
	}
	return IsMaintainsFarmlandBlock(c.GetBlock(x, y+1, z))
}

func (c *Cache) randomTickFarmlandWithChunk(ch *Chunk, x, y, z int, state uint16, res *BlockUpdateResult) {
	moisture := farmingVal[state]
	if c.isFarmlandHydratedWithChunk(ch, x, y, z) || c.IsRainingAt(x, y+1, z) {
		if moisture < 7 && stateFarmlandMoisture[7] != 0 {
			c.setBlockRecorded(x, y, z, stateFarmlandMoisture[7], res)
		}
		return
	}
	if moisture > 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			c.setBlockRecorded(x, y, z, nextState, res)
		}
		return
	}
	var above uint16
	if y+1 < c.maxY() {
		if ch != nil && ch.X == int32(x>>4) && ch.Z == int32(z>>4) {
			above = ch.GetBlock(x&15, y+1, z&15)
		} else {
			above = c.GetBlock(x, y+1, z)
		}
	}
	if above == StateAir || int(above) >= totalBlockStates || farmingFlags[above]&ffMaintainsFarmland == 0 {
		c.turnFarmlandToDirt(x, y, z, res)
	}
}

func (c *Cache) stepFarmlandUpdate(x, y, z int, res *BlockUpdateResult) {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return
	}
	ensureFarmingTables()
	st := c.GetBlock(x, y, z)
	if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtFarmland {
		return
	}
	if !c.CanFarmlandSurviveAt(x, y, z) {
		c.turnFarmlandToDirt(x, y, z, res)
	}
}

func (c *Cache) turnFarmlandToDirt(x, y, z int, res *BlockUpdateResult) bool {
	if !c.setBlockRecorded(x, y, z, StateDirt, res) {
		return false
	}
	res.EntityPushUps = append(res.EntityPushUps, EntityPushUp{
		Pos:     BlockPos{X: x, Y: y, Z: z},
		OldTopY: 15.0 / 16.0,
		NewTopY: 1.0,
	})
	c.runNeighborSupportPass(x, y, z, res)
	c.scheduleAround(x, y, z)
	return true
}

// TrampleFarmland turns minecraft:farmland at (x, y, z) into minecraft:dirt,
// records an entity push-up from 15/16 to 16/16, and breaks any crop planted
// on top of it (vanilla FarmlandBlock.fallOn / turnToDirt).
func (c *Cache) TrampleFarmland(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	ensureFarmingTables()
	st := c.GetBlock(x, y, z)
	if int(st) >= totalBlockStates || farmingRTDispatch[st]&rtKindMask != rtFarmland {
		return false, res
	}
	ok := c.turnFarmlandToDirt(x, y, z, &res)
	return ok, res
}

// FarmlandMinTrampleVolume is the minimum entity bounding-box volume
// (`width * width * height > 0.512f`) required to trample farmland in vanilla
// `FarmlandBlock.fallOn`.
const FarmlandMinTrampleVolume = 0.512

// CanEntityTrampleFarmland reports whether a landing living entity (player or mob)
// tramples farmland on impact, matching vanilla 26.1.2 `FarmlandBlock.fallOn`:
//   - Requires `double(rng.Float32()) < fallDistance - 0.5`.
//   - Non-player entities require `mobGriefing == true`.
//   - Entity bounding-box volume (`float32(width) * float32(width) * float32(height)`) must exceed `0.512f`.
func CanEntityTrampleFarmland(isPlayer, mobGriefing bool, width, height, fallDistance float64, rng *rand.Rand) bool {
	if fallDistance <= 0.5 {
		return false
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if float64(rng.Float32()) >= fallDistance-0.5 {
		return false
	}
	if !isPlayer && !mobGriefing {
		return false
	}
	w := float32(width)
	h := float32(height)
	return w*w*h > float32(FarmlandMinTrampleVolume)
}

// TillSoilAt converts grass_block, dirt, or dirt_path (when air is above) into
// minecraft:farmland[moisture=0], or coarse_dirt / rooted_dirt into
// minecraft:dirt (vanilla HoeItem behavior).
func (c *Cache) TillSoilAt(x, y, z int) (bool, BlockUpdateResult) {
	var res BlockUpdateResult
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false, res
	}
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return false, res
	}
	if info.Name == "minecraft:rooted_dirt" {
		ok, res = c.ApplyBlockWithUpdates(x, y, z, StateDirt)
		return ok, res
	}
	if y+1 < maxY && !isAirState(c.GetBlock(x, y+1, z)) {
		return false, res
	}
	switch info.Name {
	case "minecraft:grass_block", "minecraft:dirt", "minecraft:dirt_path":
		ensureFarmingTables()
		farmland := stateFarmlandMoisture[0]
		if farmland == 0 {
			return false, res
		}
		ok, res = c.ApplyBlockWithUpdates(x, y, z, farmland)
		return ok, res
	case "minecraft:coarse_dirt":
		ok, res = c.ApplyBlockWithUpdates(x, y, z, StateDirt)
		return ok, res
	}
	return false, res
}
