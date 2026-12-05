package server

import (
	"math"
	"math/bits"
	"strings"
	"sync"

	"regionio/internal/world"
)

// --- Vanilla 26.1.2 MapColor & Brightness ---

// MapBrightness represents the 4 shade levels of each MapColor (MapColor.Brightness).
type MapBrightness byte

const (
	MapBrightnessLow    MapBrightness = 0 // modifier 180
	MapBrightnessNormal MapBrightness = 1 // modifier 220
	MapBrightnessHigh   MapBrightness = 2 // modifier 255
	MapBrightnessLowest MapBrightness = 3 // modifier 135
)

// Modifier returns the RGB brightness multiplier (180, 220, 255, or 135).
func (b MapBrightness) Modifier() int {
	switch b & 3 {
	case MapBrightnessLow:
		return 180
	case MapBrightnessNormal:
		return 220
	case MapBrightnessHigh:
		return 255
	default:
		return 135
	}
}

// Vanilla 26.1.2 MapColor base IDs (0..61).
const (
	MapColorNone                 byte = 0
	MapColorGrass                byte = 1
	MapColorSand                 byte = 2
	MapColorWool                 byte = 3
	MapColorFire                 byte = 4
	MapColorIce                  byte = 5
	MapColorMetal                byte = 6
	MapColorPlant                byte = 7
	MapColorSnow                 byte = 8
	MapColorClay                 byte = 9
	MapColorDirt                 byte = 10
	MapColorStone                byte = 11
	MapColorWater                byte = 12
	MapColorWood                 byte = 13
	MapColorQuartz               byte = 14
	MapColorOrange               byte = 15
	MapColorMagenta              byte = 16
	MapColorLightBlue            byte = 17
	MapColorYellow               byte = 18
	MapColorLightGreen           byte = 19
	MapColorPink                 byte = 20
	MapColorGray                 byte = 21
	MapColorLightGray            byte = 22
	MapColorCyan                 byte = 23
	MapColorPurple               byte = 24
	MapColorBlue                 byte = 25
	MapColorBrown                byte = 26
	MapColorGreen                byte = 27
	MapColorRed                  byte = 28
	MapColorBlack                byte = 29
	MapColorGold                 byte = 30
	MapColorDiamond              byte = 31
	MapColorLapis                byte = 32
	MapColorEmerald              byte = 33
	MapColorPodzol               byte = 34
	MapColorNether               byte = 35
	MapColorTerracottaWhite      byte = 36
	MapColorTerracottaOrange     byte = 37
	MapColorTerracottaMagenta    byte = 38
	MapColorTerracottaLightBlue  byte = 39
	MapColorTerracottaYellow     byte = 40
	MapColorTerracottaLightGreen byte = 41
	MapColorTerracottaPink       byte = 42
	MapColorTerracottaGray       byte = 43
	MapColorTerracottaLightGray  byte = 44
	MapColorTerracottaCyan       byte = 45
	MapColorTerracottaPurple     byte = 46
	MapColorTerracottaBlue       byte = 47
	MapColorTerracottaBrown      byte = 48
	MapColorTerracottaGreen      byte = 49
	MapColorTerracottaRed        byte = 50
	MapColorTerracottaBlack      byte = 51
	MapColorCrimsonNylium        byte = 52
	MapColorCrimsonStem          byte = 53
	MapColorCrimsonHyphae        byte = 54
	MapColorWarpedNylium         byte = 55
	MapColorWarpedStem           byte = 56
	MapColorWarpedHyphae         byte = 57
	MapColorWarpedWartBlock      byte = 58
	MapColorDeepslate            byte = 59
	MapColorRawIron              byte = 60
	MapColorGlowLichen           byte = 61
)

// vanillaMapColorRGB holds the exact 24-bit RGB color for each MapColor ID (0..61) in 26.1.2.
var vanillaMapColorRGB = [64]uint32{
	0:  0x000000, // NONE
	1:  8368696,  // GRASS
	2:  16247203, // SAND
	3:  13092807, // WOOL
	4:  16711680, // FIRE
	5:  10526975, // ICE
	6:  10987431, // METAL
	7:  31744,    // PLANT
	8:  16777215, // SNOW
	9:  10791096, // CLAY
	10: 9923917,  // DIRT
	11: 7368816,  // STONE
	12: 4210943,  // WATER
	13: 9402184,  // WOOD
	14: 16776437, // QUARTZ
	15: 14188339, // COLOR_ORANGE
	16: 11685080, // COLOR_MAGENTA
	17: 6724056,  // COLOR_LIGHT_BLUE
	18: 15066419, // COLOR_YELLOW
	19: 8375321,  // COLOR_LIGHT_GREEN
	20: 15892389, // COLOR_PINK
	21: 5000268,  // COLOR_GRAY
	22: 10066329, // COLOR_LIGHT_GRAY
	23: 5013401,  // COLOR_CYAN
	24: 8339378,  // COLOR_PURPLE
	25: 3361970,  // COLOR_BLUE
	26: 6704179,  // COLOR_BROWN
	27: 6717235,  // COLOR_GREEN
	28: 10040115, // COLOR_RED
	29: 1644825,  // COLOR_BLACK
	30: 16445005, // GOLD
	31: 6085589,  // DIAMOND
	32: 4882687,  // LAPIS
	33: 55610,    // EMERALD
	34: 8476209,  // PODZOL
	35: 7340544,  // NETHER
	36: 13742497, // TERRACOTTA_WHITE
	37: 10441252, // TERRACOTTA_ORANGE
	38: 9787244,  // TERRACOTTA_MAGENTA
	39: 7367818,  // TERRACOTTA_LIGHT_BLUE
	40: 12223780, // TERRACOTTA_YELLOW
	41: 6780213,  // TERRACOTTA_LIGHT_GREEN
	42: 10505550, // TERRACOTTA_PINK
	43: 3746083,  // TERRACOTTA_GRAY
	44: 8874850,  // TERRACOTTA_LIGHT_GRAY
	45: 5725276,  // TERRACOTTA_CYAN
	46: 8014168,  // TERRACOTTA_PURPLE
	47: 4996700,  // TERRACOTTA_BLUE
	48: 4993571,  // TERRACOTTA_BROWN
	49: 5001770,  // TERRACOTTA_GREEN
	50: 9321518,  // TERRACOTTA_RED
	51: 2430480,  // TERRACOTTA_BLACK
	52: 12398641, // CRIMSON_NYLIUM
	53: 9715553,  // CRIMSON_STEM
	54: 6035741,  // CRIMSON_HYPHAE
	55: 1474182,  // WARPED_NYLIUM
	56: 3837580,  // WARPED_STEM
	57: 5647422,  // WARPED_HYPHAE
	58: 1356933,  // WARPED_WART_BLOCK
	59: 6579300,  // DEEPSLATE
	60: 14200723, // RAW_IRON
	61: 8365974,  // GLOW_LICHEN
}

// PackMapColor packs a base MapColor ID (0..61) and MapBrightness (0..3) into
// the single byte stored in MapItemSavedData.Colors (MapColor.getPackedId).
func PackMapColor(colorID byte, brightness MapBrightness) byte {
	if colorID == MapColorNone || colorID > 61 {
		return 0
	}
	return (colorID << 2) | (byte(brightness) & 3)
}

// UnpackMapColor splits a packed map color byte into its base MapColor ID and MapBrightness.
func UnpackMapColor(packed byte) (colorID byte, brightness MapBrightness) {
	colorID = packed >> 2
	if colorID == MapColorNone || colorID > 61 {
		return MapColorNone, MapBrightnessLow
	}
	return colorID, MapBrightness(packed & 3)
}

// CalculateMapARGB returns the 32-bit ARGB color for a packed map color byte,
// matching MapColor.getColorFromPackedId.
func CalculateMapARGB(packed byte) uint32 {
	colorID, brightness := UnpackMapColor(packed)
	if colorID == MapColorNone {
		return 0
	}
	rgb := vanillaMapColorRGB[colorID]
	mod := uint32(brightness.Modifier())
	r := ((rgb >> 16) & 0xFF) * mod / 255
	g := ((rgb >> 8) & 0xFF) * mod / 255
	b := (rgb & 0xFF) * mod / 255
	return 0xFF000000 | (r << 16) | (g << 8) | b
}

var (
	stateMapColorOnce  sync.Once
	stateMapColorTable [65536]byte
)

func initStateMapColorTable() {
	for st := 1; st < len(stateMapColorTable); st++ {
		if name := world.BlockName(uint16(st)); name != "" {
			stateMapColorTable[st] = BlockNameMapColor(name)
		}
	}
}

func isColoredMapBlockState(state uint16) bool {
	return stateMapColorTable[state] != MapColorNone
}

// BlockStateMapColor returns the vanilla 26.1.2 base MapColor ID (0..61) for a block state.
func BlockStateMapColor(state uint16) byte {
	if state == world.StateAir {
		return MapColorNone
	}
	stateMapColorOnce.Do(initStateMapColorTable)
	return stateMapColorTable[state]
}

// BlockNameMapColor resolves a canonical block identifier to its vanilla 26.1.2 MapColor ID (0..61).
func BlockNameMapColor(name string) byte {
	short := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "minecraft:")
	if short == "" {
		return MapColorNone
	}

	// 1. Exact matches for common terrain, fluid, ore, and decoration blocks.
	switch short {
	case "air", "cave_air", "void_air", "barrier", "light", "structure_void",
		"glass", "glass_pane", "torch", "wall_torch", "soul_torch", "soul_wall_torch",
		"redstone_torch", "redstone_wall_torch", "redstone_wire", "repeater", "comparator",
		"lever", "tripwire", "tripwire_hook", "ladder", "rail", "powered_rail",
		"detector_rail", "activator_rail", "flower_pot", "End_rod", "end_rod":
		return MapColorNone
	case "grass_block", "slime_block":
		return MapColorGrass
	case "water", "bubble_column", "kelp", "kelp_plant", "seagrass", "tall_seagrass":
		return MapColorWater
	case "lava", "fire", "tnt", "redstone_block":
		return MapColorFire
	case "ice", "packed_ice", "blue_ice", "frosted_ice":
		return MapColorIce
	case "snow", "snow_block", "powder_snow":
		return MapColorSnow
	case "clay":
		return MapColorClay
	case "dirt", "coarse_dirt", "rooted_dirt", "farmland", "dirt_path", "packed_mud",
		"brown_mushroom_block", "jukebox", "note_block":
		return MapColorDirt
	case "podzol", "campfire", "soul_campfire":
		return MapColorPodzol
	case "mycelium", "amethyst_block", "budding_amethyst", "amethyst_cluster",
		"large_amethyst_bud", "medium_amethyst_bud", "small_amethyst_bud",
		"chorus_plant", "chorus_flower", "shulker_box", "repeating_command_block":
		return MapColorPurple
	case "sand", "sandstone", "chiseled_sandstone", "cut_sandstone", "smooth_sandstone",
		"sandstone_slab", "sandstone_stairs", "sandstone_wall", "cut_sandstone_slab",
		"smooth_sandstone_slab", "smooth_sandstone_stairs", "glowstone", "end_stone",
		"end_stone_bricks", "end_stone_brick_slab", "end_stone_brick_stairs", "end_stone_brick_wall",
		"bone_block", "scaffolding", "turtle_egg", "ochre_froglight", "suspicious_sand":
		return MapColorSand
	case "red_sand", "red_sandstone", "chiseled_red_sandstone", "cut_red_sandstone",
		"smooth_red_sandstone", "red_sandstone_slab", "red_sandstone_stairs", "red_sandstone_wall",
		"pumpkin", "carved_pumpkin", "jack_o_lantern", "terracotta", "honey_block",
		"honeycomb_block", "copper_block", "cut_copper", "cut_copper_slab", "cut_copper_stairs",
		"lightning_rod":
		return MapColorOrange
	case "gravel", "Suspicious_gravel", "suspicious_gravel", "stone", "cobblestone",
		"mossy_cobblestone", "smooth_stone", "stone_bricks", "mossy_stone_bricks",
		"cracked_stone_bricks", "chiseled_stone_bricks", "andesite", "polished_andesite",
		"bedrock", "furnace", "blast_furnace", "smoker", "dispenser", "dropper",
		"observer", "piston", "sticky_piston", "piston_head", "spawner", "trial_spawner",
		"vault", "stonecutter", "cauldron", "water_cauldron", "lava_cauldron",
		"powder_snow_cauldron", "hopper", "ender_chest":
		return MapColorStone
	case "iron_block", "iron_door", "iron_trapdoor", "iron_bars", "anvil",
		"chipped_anvil", "damaged_anvil", "heavy_weighted_pressure_plate",
		"grindstone", "lantern", "soul_lantern", "chain", "lodestone", "brewing_stand":
		return MapColorMetal
	case "gold_block", "raw_gold_block", "light_weighted_pressure_plate", "bell":
		return MapColorGold
	case "diamond_block", "beacon", "prismarine_bricks", "prismarine_brick_slab",
		"prismarine_brick_stairs", "dark_prismarine", "dark_prismarine_slab",
		"dark_prismarine_stairs", "conduit":
		return MapColorDiamond
	case "lapis_block":
		return MapColorLapis
	case "emerald_block":
		return MapColorEmerald
	case "raw_iron_block":
		return MapColorRawIron
	case "glow_lichen", "verdant_froglight":
		return MapColorGlowLichen
	case "calcite":
		return MapColorTerracottaWhite
	case "tuff", "polished_tuff", "tuff_bricks", "chiseled_tuff", "chiseled_tuff_bricks",
		"tuff_slab", "tuff_stairs", "tuff_wall":
		return MapColorTerracottaGray
	case "mud", "mangrove_mud_roots":
		return MapColorTerracottaCyan
	case "dripstone_block", "pointed_dripstone":
		return MapColorTerracottaBrown
	case "netherrack", "nether_bricks", "cracked_nether_bricks", "chiseled_nether_bricks",
		"red_nether_bricks", "nether_brick_fence", "nether_brick_slab", "nether_brick_stairs",
		"nether_brick_wall", "nether_gold_ore", "nether_quartz_ore", "magma_block":
		return MapColorNether
	case "crimson_nylium":
		return MapColorCrimsonNylium
	case "crimson_stem", "stripped_crimson_stem", "crimson_planks", "crimson_slab",
		"crimson_stairs", "crimson_fence", "crimson_fence_gate", "crimson_door", "crimson_trapdoor":
		return MapColorCrimsonStem
	case "crimson_hyphae", "stripped_crimson_hyphae":
		return MapColorCrimsonHyphae
	case "warped_nylium":
		return MapColorWarpedNylium
	case "warped_stem", "stripped_warped_stem", "warped_planks", "warped_slab",
		"warped_stairs", "warped_fence", "warped_fence_gate", "warped_door", "warped_trapdoor":
		return MapColorWarpedStem
	case "warped_hyphae", "stripped_warped_hyphae":
		return MapColorWarpedHyphae
	case "warped_wart_block":
		return MapColorWarpedWartBlock
	case "obsidian", "crying_obsidian", "coal_block", "ancient_debris", "netherite_block",
		"basalt", "polished_basalt", "smooth_basalt", "blackstone", "polished_blackstone",
		"polished_blackstone_bricks", "gilded_blackstone", "respawn_anchor", "end_portal",
		"end_gateway", "dragon_egg", "sculk", "sculk_vein", "sculk_catalyst", "sculk_shrieker":
		return MapColorBlack
	case "soul_sand", "soul_soil":
		return MapColorBrown
	case "cobweb", "mushroom_stem":
		return MapColorWool
	case "sponge", "wet_sponge", "hay_block", "bee_nest":
		return MapColorYellow
	case "melon":
		return MapColorLightGreen
	case "bricks", "brick_slab", "brick_stairs", "brick_wall", "nether_wart_block",
		"nether_wart", "red_mushroom_block", "shroomlight", "enchanting_table":
		return MapColorRed
	case "prismarine", "prismarine_slab", "prismarine_stairs", "prismarine_wall",
		"sculk_sensor", "calibrated_sculk_sensor":
		return MapColorCyan
	case "dried_kelp_block", "end_portal_frame", "sea_pickle":
		return MapColorGreen
	case "crafting_table", "bookshelf", "chiseled_bookshelf", "lectern", "chest",
		"trapped_chest", "barrel", "composter", "fletching_table", "loom",
		"cartography_table", "smithing_table", "beehive", "daylight_detector", "dead_bush":
		return MapColorWood
	}

	// 2. Wood species & stone families.
	switch {
	case strings.Contains(short, "deepslate"):
		return MapColorDeepslate
	case strings.HasPrefix(short, "granite") || strings.HasPrefix(short, "polished_granite") ||
		strings.HasPrefix(short, "jungle_") || strings.HasPrefix(short, "stripped_jungle_") ||
		strings.HasPrefix(short, "mud_brick"):
		return MapColorDirt
	case strings.HasPrefix(short, "diorite") || strings.HasPrefix(short, "polished_diorite") ||
		strings.HasPrefix(short, "quartz_") || strings.HasPrefix(short, "smooth_quartz") ||
		strings.HasPrefix(short, "chiseled_quartz") || short == "sea_lantern" || short == "target" ||
		strings.HasPrefix(short, "pale_oak_"):
		return MapColorQuartz
	case strings.HasPrefix(short, "birch_") || strings.HasPrefix(short, "stripped_birch_"):
		return MapColorSand
	case strings.HasPrefix(short, "spruce_") || strings.HasPrefix(short, "stripped_spruce_"):
		return MapColorPodzol
	case strings.HasPrefix(short, "acacia_") || strings.HasPrefix(short, "stripped_acacia_"):
		return MapColorOrange
	case strings.HasPrefix(short, "dark_oak_") || strings.HasPrefix(short, "stripped_dark_oak_"):
		return MapColorBrown
	case strings.HasPrefix(short, "mangrove_") || strings.HasPrefix(short, "stripped_mangrove_"):
		return MapColorRed
	case strings.HasPrefix(short, "cherry_leaves") || short == "pink_petals":
		return MapColorPink
	case strings.HasPrefix(short, "cherry_") || strings.HasPrefix(short, "stripped_cherry_"):
		return MapColorTerracottaPink
	case strings.HasPrefix(short, "bamboo_"):
		return MapColorYellow
	case strings.HasPrefix(short, "oak_") || strings.HasPrefix(short, "stripped_oak_"):
		if strings.HasSuffix(short, "_leaves") || strings.HasSuffix(short, "_sapling") {
			return MapColorPlant
		}
		return MapColorWood
	}

	// 3. Terracotta (16 dye colors).
	if strings.HasSuffix(short, "_terracotta") && !strings.HasSuffix(short, "_glazed_terracotta") {
		switch strings.TrimSuffix(short, "_terracotta") {
		case "white":
			return MapColorTerracottaWhite
		case "orange":
			return MapColorTerracottaOrange
		case "magenta":
			return MapColorTerracottaMagenta
		case "light_blue":
			return MapColorTerracottaLightBlue
		case "yellow":
			return MapColorTerracottaYellow
		case "lime":
			return MapColorTerracottaLightGreen
		case "pink":
			return MapColorTerracottaPink
		case "gray":
			return MapColorTerracottaGray
		case "light_gray":
			return MapColorTerracottaLightGray
		case "cyan":
			return MapColorTerracottaCyan
		case "purple":
			return MapColorTerracottaPurple
		case "blue":
			return MapColorTerracottaBlue
		case "brown":
			return MapColorTerracottaBrown
		case "green":
			return MapColorTerracottaGreen
		case "red":
			return MapColorTerracottaRed
		case "black":
			return MapColorTerracottaBlack
		}
	}

	// 4. Dyed blocks (wool, carpet, concrete, concrete_powder, stained_glass, glazed_terracotta, shulker_box, bed, banner).
	for _, prefix := range []struct {
		dye   string
		color byte
	}{
		{"light_blue_", MapColorLightBlue},
		{"light_gray_", MapColorLightGray},
		{"white_", MapColorSnow},
		{"orange_", MapColorOrange},
		{"magenta_", MapColorMagenta},
		{"yellow_", MapColorYellow},
		{"lime_", MapColorLightGreen},
		{"pink_", MapColorPink},
		{"gray_", MapColorGray},
		{"cyan_", MapColorCyan},
		{"purple_", MapColorPurple},
		{"blue_", MapColorBlue},
		{"brown_", MapColorBrown},
		{"green_", MapColorGreen},
		{"red_", MapColorRed},
		{"black_", MapColorBlack},
	} {
		if strings.HasPrefix(short, prefix.dye) {
			if strings.HasSuffix(short, "_stained_glass_pane") || strings.HasSuffix(short, "_candle") {
				return MapColorNone
			}
			return prefix.color
		}
	}

	// 5. Foliage, plants, crops, leaves, saplings, flowers.
	if strings.HasSuffix(short, "_leaves") || strings.HasSuffix(short, "_sapling") ||
		strings.HasSuffix(short, "_tulip") || strings.HasSuffix(short, "_bush") ||
		strings.HasSuffix(short, "_fern") || strings.HasSuffix(short, "_grass") ||
		strings.HasPrefix(short, "potted_") ||
		short == "fern" || short == "vine" || short == "lily_pad" ||
		short == "sugar_cane" || short == "cactus" || short == "bamboo" ||
		short == "wheat" || short == "carrots" || short == "potatoes" ||
		short == "beetroots" || short == "pumpkin_stem" || short == "melon_stem" ||
		short == "moss_block" || short == "moss_carpet" || short == "azalea" ||
		short == "flowering_azalea" || short == "dandelion" || short == "poppy" ||
		short == "blue_orchid" || short == "allium" || short == "azure_bluet" ||
		short == "oxeye_daisy" || short == "cornflower" || short == "lily_of_the_valley" ||
		short == "sunflower" || short == "lilac" || short == "rose_bush" ||
		short == "peony" || short == "wither_rose" || short == "torchflower" ||
		short == "pitcher_plant" || short == "big_dripleaf" || short == "small_dripleaf" ||
		short == "spore_blossom" || short == "cocoa" || short == "wildflowers" ||
		short == "leaf_litter" || short == "cactus_flower" {
		return MapColorPlant
	}

	// 6. Copper oxidation states.
	if strings.Contains(short, "copper") {
		switch {
		case strings.Contains(short, "oxidized"):
			return MapColorWarpedWartBlock
		case strings.Contains(short, "weathered"):
			return MapColorGlowLichen
		case strings.Contains(short, "exposed"):
			return MapColorTerracottaLightGray
		default:
			return MapColorOrange
		}
	}

	// 7. Ores and stone variants.
	if strings.HasSuffix(short, "_ore") || strings.Contains(short, "stone") ||
		strings.Contains(short, "cobble") || strings.Contains(short, "andesite") {
		return MapColorStone
	}
	if strings.Contains(short, "planks") || strings.Contains(short, "log") ||
		strings.Contains(short, "wood") || strings.Contains(short, "fence") {
		return MapColorWood
	}

	return MapColorNone
}

// --- Updating Map Colors from World Blocks (Vanilla MapItem.update) ---

type mapChunkSurface struct {
	cx, cz     int32
	loaded     bool
	topY       [256]int16
	topColor   [256]byte
	waterDepth [256]uint16
}

type mapRenderScratch struct {
	stripCX    int32
	hasStrip   bool
	strip      map[int32]*mapChunkSurface
	chunkBufs  []mapChunkSurface
	chunkUsed  int
	colors     [MapPixelCount]byte
	written    [MapPixelCount / 64]uint64
	anyWritten bool
}

var mapRenderScratchPool = sync.Pool{
	New: func() any {
		return &mapRenderScratch{
			strip:     make(map[int32]*mapChunkSurface, 12),
			chunkBufs: make([]mapChunkSurface, 12),
		}
	},
}

func acquireMapRenderScratch() *mapRenderScratch {
	sc := mapRenderScratchPool.Get().(*mapRenderScratch)
	sc.hasStrip = false
	sc.chunkUsed = 0
	clear(sc.strip)
	if sc.anyWritten {
		clear(sc.written[:])
		sc.anyWritten = false
	}
	return sc
}

func releaseMapRenderScratch(sc *mapRenderScratch) {
	if sc == nil {
		return
	}
	clear(sc.strip)
	sc.hasStrip = false
	sc.chunkUsed = 0
	if sc.anyWritten {
		clear(sc.written[:])
		sc.anyWritten = false
	}
	mapRenderScratchPool.Put(sc)
}

func (sc *mapRenderScratch) getChunkSurface(cache *world.Cache, cx, cz int32) *mapChunkSurface {
	if !sc.hasStrip || sc.stripCX != cx {
		clear(sc.strip)
		sc.chunkUsed = 0
		sc.stripCX = cx
		sc.hasStrip = true
	}
	if surf, ok := sc.strip[cz]; ok {
		return surf
	}
	if sc.chunkUsed >= len(sc.chunkBufs) {
		sc.chunkBufs = append(sc.chunkBufs, mapChunkSurface{})
	}
	surf := &sc.chunkBufs[sc.chunkUsed]
	sc.chunkUsed++
	sampleChunkMapSurface(cache, cx, cz, surf)
	sc.strip[cz] = surf
	return surf
}

// sampleChunkMapSurface computes topY, topColor, and waterDepth for all 256
// columns in loaded chunk (cx, cz) in a single bottom-to-top pass over non-empty
// sections, matching sampleColumnMapColorAndHeight column-for-column.
func sampleChunkMapSurface(cache *world.Cache, cx, cz int32, dst *mapChunkSurface) {
	dst.cx = cx
	dst.cz = cz
	if !cache.IsChunkLoaded(cx, cz) {
		dst.loaded = false
		return
	}
	dst.loaded = true
	for i := 0; i < 256; i++ {
		dst.topY[i] = int16(world.MinY)
		dst.topColor[i] = MapColorStone
		dst.waterDepth[i] = 0
	}
	var lastY [256]int16
	var hasLast [256]bool
	matches := cache.LoadedChunkMatchingBlocks(cx, cz, isColoredMapBlockState)
	for _, m := range matches {
		lx := m[0] & 15
		lz := m[2] & 15
		ci := lx + lz*16
		y := int16(m[1])
		c := stateMapColorTable[uint16(m[3])]
		if c == MapColorWater {
			if hasLast[ci] && dst.topColor[ci] == MapColorWater && y == lastY[ci]+1 {
				dst.waterDepth[ci]++
			} else {
				dst.waterDepth[ci] = 0
			}
		} else {
			dst.waterDepth[ci] = 0
		}
		dst.topY[ci] = y + 1
		dst.topColor[ci] = c
		lastY[ci] = y
		hasLast[ci] = true
	}
}

// UpdateMapTerrainForPlayer scans the loaded world blocks around session and updates
// data.Colors using the vanilla 26.1.2 MapItem.update algorithm (height difference
// shading relative to the block to the north, water depth shading, and dithered circular edge).
// Returns the dirty MapColorPatch if any pixel changed, or nil otherwise.
func (s *Server) UpdateMapTerrainForPlayer(session *PlayerSession, data *MapItemSavedData) *MapColorPatch {
	if s == nil || session == nil || data == nil {
		return nil
	}
	dim := session.Dimension()
	session.mu.RLock()
	x, z := session.position[0], session.position[2]
	session.mu.RUnlock()
	return s.UpdateMapTerrainAt(dim, x, z, data)
}

// UpdateMapTerrainAt scans world blocks in dimension around (entityX, entityZ) and
// updates data.Colors. Returns a MapColorPatch covering all modified pixels, or nil if unchanged.
func (s *Server) UpdateMapTerrainAt(dimension string, entityX, entityZ float64, data *MapItemSavedData) *MapColorPatch {
	if s == nil || data == nil {
		return nil
	}
	data.mu.RLock()
	locked := data.Locked
	mapDim := world.NormalizeDimension(data.Dimension)
	scale := data.Scale
	centerX := int(data.CenterX)
	centerZ := int(data.CenterZ)
	hasBanners := len(data.Banners) > 0
	data.mu.RUnlock()

	if locked || world.NormalizeDimension(dimension) != mapDim {
		return nil
	}
	cache := s.chunksForDimension(mapDim)
	if cache == nil {
		return nil
	}

	isNether := mapDim == world.DimensionNether
	entBlockX := int(math.Floor(entityX))
	entBlockZ := int(math.Floor(entityZ))
	if !isNether && !cache.IsChunkLoaded(int32(entBlockX>>4), int32(entBlockZ>>4)) {
		_ = cache.GetBlock(entBlockX, world.MinY, entBlockZ)
	}

	stateMapColorOnce.Do(initStateMapColorTable)

	blocksPerPixel := 1 << scale
	cellArea := blocksPerPixel * blocksPerPixel
	invCellArea := 1.0 / float64(cellArea)
	heightScale := 4.0 / float64(blocksPerPixel+4)
	baseCellX := centerX / blocksPerPixel
	baseCellZ := centerZ / blocksPerPixel
	playerPixelX := int(math.Floor(entityX-float64(centerX)))/blocksPerPixel + MapHalfSize
	playerPixelZ := int(math.Floor(entityZ-float64(centerZ)))/blocksPerPixel + MapHalfSize
	radius := 128 / blocksPerPixel
	if isNether {
		radius /= 2
	}
	if radius < 1 {
		radius = 1
	}
	radiusSq := radius * radius
	outerRingSq := (radius - 2) * (radius - 2)

	sc := acquireMapRenderScratch()
	defer releaseMapRenderScratch(sc)

	startPX := playerPixelX - radius + 1
	if startPX < 0 {
		startPX = 0
	}
	endPX := playerPixelX + radius
	if endPX > MapWidth {
		endPX = MapWidth
	}
	startPZ := playerPixelZ - radius - 1
	if startPZ < -1 {
		startPZ = -1
	}
	endPZ := playerPixelZ + radius
	if endPZ > MapHeight {
		endPZ = MapHeight
	}

	for px := startPX; px < endPX; px++ {
		prevAvgY := 0.0
		dx := px - playerPixelX
		dxSq := dx * dx
		worldBaseX := (baseCellX + px - MapHalfSize) * blocksPerPixel
		cx := int32(worldBaseX >> 4)

		for pz := startPZ; pz < endPZ; pz++ {
			dz := pz - playerPixelZ
			distSq := dxSq + dz*dz
			if distSq > radiusSq {
				continue
			}
			isOuterRing := distSq > outerRingSq

			worldBaseZ := (baseCellZ + pz - MapHalfSize) * blocksPerPixel

			var dominantColor byte
			var waterDepth int
			var avgY float64

			if isNether {
				if blocksPerPixel == 1 {
					topY, topColor, wDepth := sampleNetherColumn(worldBaseX, worldBaseZ)
					dominantColor = topColor
					waterDepth = wDepth
					avgY = float64(topY)
				} else {
					var colorCounts [64]int
					waterDepthTotal := 0
					bestCount := 0
					for ox := 0; ox < blocksPerPixel; ox++ {
						wx := worldBaseX + ox
						for oz := 0; oz < blocksPerPixel; oz++ {
							wz := worldBaseZ + oz
							topY, topColor, wDepth := sampleNetherColumn(wx, wz)
							waterDepthTotal += wDepth
							avgY += float64(topY) * invCellArea
							if topColor >= 1 && topColor <= 61 {
								colorCounts[topColor]++
								cnt := colorCounts[topColor]
								if cnt > bestCount || (cnt == bestCount && topColor < dominantColor) {
									bestCount = cnt
									dominantColor = topColor
								}
							}
						}
					}
					waterDepth = waterDepthTotal / cellArea
				}
			} else {
				cz := int32(worldBaseZ >> 4)
				surf := sc.getChunkSurface(cache, cx, cz)
				if !surf.loaded {
					continue
				}
				if blocksPerPixel == 1 {
					ci := (worldBaseX & 15) + (worldBaseZ&15)*16
					dominantColor = surf.topColor[ci]
					waterDepth = int(surf.waterDepth[ci])
					avgY = float64(surf.topY[ci])
				} else {
					var colorCounts [64]int
					waterDepthTotal := 0
					bestCount := 0
					lx0 := worldBaseX & 15
					lz0 := worldBaseZ & 15
					for ox := 0; ox < blocksPerPixel; ox++ {
						lx := lx0 + ox
						for oz := 0; oz < blocksPerPixel; oz++ {
							ci := lx + (lz0+oz)*16
							topColor := surf.topColor[ci]
							waterDepthTotal += int(surf.waterDepth[ci])
							avgY += float64(surf.topY[ci]) * invCellArea
							if topColor >= 1 && topColor <= 61 {
								colorCounts[topColor]++
								cnt := colorCounts[topColor]
								if cnt > bestCount || (cnt == bestCount && topColor < dominantColor) {
									bestCount = cnt
									dominantColor = topColor
								}
							}
						}
					}
					waterDepth = waterDepthTotal / cellArea
				}
			}

			var brightness MapBrightness
			if dominantColor == MapColorWater {
				shadeVal := float64(waterDepth)*0.1 + float64((px+pz)&1)*0.2
				if shadeVal < 0.5 {
					brightness = MapBrightnessHigh
				} else if shadeVal > 0.9 {
					brightness = MapBrightnessLow
				} else {
					brightness = MapBrightnessNormal
				}
			} else {
				diff := (avgY-prevAvgY)*heightScale + (float64((px+pz)&1)-0.5)*0.4
				if diff > 0.6 {
					brightness = MapBrightnessHigh
				} else if diff < -0.6 {
					brightness = MapBrightnessLow
				} else {
					brightness = MapBrightnessNormal
				}
			}

			prevAvgY = avgY

			if pz < 0 {
				continue
			}
			if isOuterRing && ((px+pz)&1) == 0 {
				continue
			}

			idx := px + pz*MapWidth
			sc.colors[idx] = PackMapColor(dominantColor, brightness)
			sc.written[idx>>6] |= uint64(1) << uint(idx&63)
			sc.anyWritten = true
		}
	}

	// Check tracked banners inside visited cells once (instead of locking data.mu 16,384 times).
	if hasBanners {
		s.checkVisitedMapBanners(cache, data, isNether, scale, baseCellX, baseCellZ, playerPixelX, playerPixelZ, startPX, endPX, startPZ, endPZ, radiusSq)
	}

	if !sc.anyWritten {
		return nil
	}

	minDirtyX, minDirtyY := MapWidth, MapHeight
	maxDirtyX, maxDirtyY := -1, -1

	data.mu.Lock()
	if data.Locked {
		data.mu.Unlock()
		return nil
	}
	for wordIdx, mask := range sc.written {
		for mask != 0 {
			bit := bits.TrailingZeros64(mask)
			mask &= mask - 1
			idx := (wordIdx << 6) | bit
			c := sc.colors[idx]
			if data.Colors[idx] != c {
				data.Colors[idx] = c
				data.Dirty = true
				px := idx & (MapWidth - 1)
				pz := idx >> 7
				if px < minDirtyX {
					minDirtyX = px
				}
				if px > maxDirtyX {
					maxDirtyX = px
				}
				if pz < minDirtyY {
					minDirtyY = pz
				}
				if pz > maxDirtyY {
					maxDirtyY = pz
				}
			}
		}
	}
	if maxDirtyX < minDirtyX || maxDirtyY < minDirtyY {
		data.mu.Unlock()
		return nil
	}
	w := maxDirtyX - minDirtyX + 1
	h := maxDirtyY - minDirtyY + 1
	buf := make([]byte, w*h)
	for y := 0; y < h; y++ {
		srcStart := minDirtyX + (minDirtyY+y)*MapWidth
		copy(buf[y*w:(y+1)*w], data.Colors[srcStart:srcStart+w])
	}
	data.mu.Unlock()
	return &MapColorPatch{
		StartX: minDirtyX,
		StartY: minDirtyY,
		Width:  w,
		Height: h,
		Colors: buf,
	}
}

func (s *Server) checkVisitedMapBanners(
	cache *world.Cache,
	data *MapItemSavedData,
	isNether bool,
	scale byte,
	baseCellX, baseCellZ int,
	playerPixelX, playerPixelZ int,
	startPX, endPX, startPZ, endPZ int,
	radiusSq int,
) {
	data.mu.Lock()
	defer data.mu.Unlock()
	for key, b := range data.Banners {
		bpx := (b.X >> scale) - baseCellX + MapHalfSize
		bpz := (b.Z >> scale) - baseCellZ + MapHalfSize
		if bpx < startPX || bpx >= endPX || bpz < startPZ || bpz >= endPZ {
			continue
		}
		dx := bpx - playerPixelX
		dz := bpz - playerPixelZ
		if dx*dx+dz*dz > radiusSq {
			continue
		}
		if !isNether && !cache.IsChunkLoaded(int32(b.X>>4), int32(b.Z>>4)) {
			continue
		}
		st := cache.GetBlock(b.X, b.Y, b.Z)
		if color, ok := BannerBlockColor(st); !ok || color != b.Color {
			delete(data.Banners, key)
			delete(data.Decorations, key)
			data.Dirty = true
		}
	}
}

func sampleNetherColumn(x, z int) (topY int, color byte, waterDepth int) {
	i := x + z*231871
	i = i*i*31287121 + i*11
	if ((i >> 20) & 1) == 0 {
		return 64, MapColorDirt, 0
	}
	return 100, MapColorStone, 0
}

func sampleColumnMapColorAndHeight(cache *world.Cache, dimension string, x, z int) (topY int, color byte, waterDepth int) {
	if dimension == world.DimensionNether {
		return sampleNetherColumn(x, z)
	}
	if cache == nil || !cache.IsChunkLoaded(int32(x>>4), int32(z>>4)) {
		return world.SeaLevel, MapColorNone, 0
	}

	stateMapColorOnce.Do(initStateMapColorTable)
	maxY := world.MinY + world.WorldHeight - 1
	for y := maxY; y >= world.MinY; y-- {
		st := cache.GetBlock(x, y, z)
		if st == world.StateAir {
			continue
		}
		c := stateMapColorTable[st]
		if c == MapColorNone {
			continue
		}
		topY = y + 1
		color = c
		if c == MapColorWater {
			for wy := y - 1; wy >= world.MinY; wy-- {
				wst := cache.GetBlock(x, wy, z)
				if wst == world.StateWater || stateMapColorTable[wst] == MapColorWater {
					waterDepth++
				} else {
					break
				}
			}
		}
		return topY, color, waterDepth
	}
	return world.MinY, MapColorStone, 0
}
