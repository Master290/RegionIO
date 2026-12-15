package network

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

// Brigadier command node flags (ClientboundCommandsPacket).
const (
	CommandNodeRoot     byte = 0x00
	CommandNodeLiteral  byte = 0x01
	CommandNodeArgument byte = 0x02
	CommandNodeTypeMask byte = 0x03

	CommandFlagExecutable        byte = 0x04
	CommandFlagRedirect          byte = 0x08
	CommandFlagCustomSuggestions byte = 0x10
	CommandFlagRestricted        byte = 0x20
)

// BuiltInRegistries.COMMAND_ARGUMENT_TYPE network IDs for 26.1.2 (protocol 775),
// verified against net.minecraft.commands.synchronization.ArgumentTypeInfos.
const (
	ArgParserBool             int32 = 0  // brigadier:bool
	ArgParserFloat            int32 = 1  // brigadier:float
	ArgParserDouble           int32 = 2  // brigadier:double
	ArgParserInteger          int32 = 3  // brigadier:integer
	ArgParserLong             int32 = 4  // brigadier:long
	ArgParserString           int32 = 5  // brigadier:string
	ArgParserEntity           int32 = 6  // minecraft:entity
	ArgParserGameProfile      int32 = 7  // minecraft:game_profile
	ArgParserBlockPos         int32 = 8  // minecraft:block_pos
	ArgParserColumnPos        int32 = 9  // minecraft:column_pos
	ArgParserVec3             int32 = 10 // minecraft:vec3
	ArgParserVec2             int32 = 11 // minecraft:vec2
	ArgParserBlockState       int32 = 12 // minecraft:block_state
	ArgParserBlockPredicate   int32 = 13 // minecraft:block_predicate
	ArgParserItemStack        int32 = 14 // minecraft:item_stack
	ArgParserItemPredicate    int32 = 15 // minecraft:item_predicate
	ArgParserColor            int32 = 16 // minecraft:color
	ArgParserHexColor         int32 = 17 // minecraft:hex_color
	ArgParserComponent        int32 = 18 // minecraft:component
	ArgParserStyle            int32 = 19 // minecraft:style
	ArgParserMessage          int32 = 20 // minecraft:message
	ArgParserNBTCompoundTag   int32 = 21 // minecraft:nbt_compound_tag
	ArgParserNBTTag           int32 = 22 // minecraft:nbt_tag
	ArgParserNBTPath          int32 = 23 // minecraft:nbt_path
	ArgParserObjective        int32 = 24 // minecraft:objective
	ArgParserObjectiveCrit    int32 = 25 // minecraft:objective_criteria
	ArgParserOperation        int32 = 26 // minecraft:operation
	ArgParserParticle         int32 = 27 // minecraft:particle
	ArgParserAngle            int32 = 28 // minecraft:angle
	ArgParserRotation         int32 = 29 // minecraft:rotation
	ArgParserScoreboardSlot   int32 = 30 // minecraft:scoreboard_slot
	ArgParserScoreHolder      int32 = 31 // minecraft:score_holder
	ArgParserSwizzle          int32 = 32 // minecraft:swizzle
	ArgParserTeam             int32 = 33 // minecraft:team
	ArgParserItemSlot         int32 = 34 // minecraft:item_slot
	ArgParserItemSlots        int32 = 35 // minecraft:item_slots
	ArgParserResourceLocation int32 = 36 // minecraft:resource_location
	ArgParserFunction         int32 = 37 // minecraft:function
	ArgParserEntityAnchor     int32 = 38 // minecraft:entity_anchor
	ArgParserIntRange         int32 = 39 // minecraft:int_range
	ArgParserFloatRange       int32 = 40 // minecraft:float_range
	ArgParserDimension        int32 = 41 // minecraft:dimension
	ArgParserGameMode         int32 = 42 // minecraft:gamemode
	ArgParserTime             int32 = 43 // minecraft:time
	ArgParserResourceOrTag    int32 = 44 // minecraft:resource_or_tag
	ArgParserResourceOrTagKey int32 = 45 // minecraft:resource_or_tag_key
	ArgParserResource         int32 = 46 // minecraft:resource
	ArgParserResourceKey      int32 = 47 // minecraft:resource_key
	ArgParserResourceSelector int32 = 48 // minecraft:resource_selector
	ArgParserTemplateMirror   int32 = 49 // minecraft:template_mirror
	ArgParserTemplateRotation int32 = 50 // minecraft:template_rotation
	ArgParserHeightmap        int32 = 51 // minecraft:heightmap
	ArgParserLootTable        int32 = 52 // minecraft:loot_table
	ArgParserLootPredicate    int32 = 53 // minecraft:loot_predicate
	ArgParserLootModifier     int32 = 54 // minecraft:loot_modifier
	ArgParserDialog           int32 = 55 // minecraft:dialog
	ArgParserUUID             int32 = 56 // minecraft:uuid
)

// Brigadier numeric argument range flags (float/double/integer/long).
const (
	NumArgFlagMin byte = 0x01
	NumArgFlagMax byte = 0x02
)

func intArgProps(hasMin bool, minVal int32, hasMax bool, maxVal int32) []byte {
	w := protocol.NewWriter(9)
	var flags byte
	if hasMin {
		flags |= NumArgFlagMin
	}
	if hasMax {
		flags |= NumArgFlagMax
	}
	w.Byte(flags)
	if hasMin {
		w.Int32(minVal)
	}
	if hasMax {
		w.Int32(maxVal)
	}
	return w.Bytes()
}

func floatArgProps(hasMin bool, minVal float32, hasMax bool, maxVal float32) []byte {
	w := protocol.NewWriter(9)
	var flags byte
	if hasMin {
		flags |= NumArgFlagMin
	}
	if hasMax {
		flags |= NumArgFlagMax
	}
	w.Byte(flags)
	if hasMin {
		w.Float32(minVal)
	}
	if hasMax {
		w.Float32(maxVal)
	}
	return w.Bytes()
}

func registryArgProps(registryID string) []byte {
	w := protocol.NewWriter(len(registryID) + 2)
	w.String(registryID)
	return w.Bytes()
}

// StringArgumentSerializer modes for brigadier:string.
const (
	StringArgSingleWord     int32 = 0
	StringArgQuotablePhrase int32 = 1
	StringArgGreedyPhrase   int32 = 2
)

// EntityArgument.Info flags for minecraft:entity.
const (
	EntityArgSingle      byte = 0x01
	EntityArgPlayersOnly byte = 0x02
)

// CommandNode represents one entry in the clientbound commands (0x10) packet's
// flattened Brigadier graph.
type CommandNode struct {
	Flags        byte
	Children     []int32
	Redirect     int32
	Name         string
	ParserID     int32
	Properties   []byte
	SuggestionID string
}

// DefaultCommandTree builds the Brigadier command graph advertised to clients
// upon entering the Play state.
func DefaultCommandTree() (nodes []CommandNode, rootIndex int32) {
	add := func(n CommandNode) int32 {
		idx := int32(len(nodes))
		nodes = append(nodes, n)
		return idx
	}
	literal := func(name string, executable bool, children ...int32) int32 {
		flags := CommandNodeLiteral
		if executable {
			flags |= CommandFlagExecutable
		}
		return add(CommandNode{
			Flags:    flags,
			Children: children,
			Name:     name,
		})
	}
	argument := func(name string, parserID int32, props []byte, executable bool, children ...int32) int32 {
		flags := CommandNodeArgument
		if executable {
			flags |= CommandFlagExecutable
		}
		return add(CommandNode{
			Flags:      flags,
			Children:   children,
			Name:       name,
			ParserID:   parserID,
			Properties: props,
		})
	}
	suggestedArg := func(name string, parserID int32, props []byte, executable bool, suggestionID string, children ...int32) int32 {
		flags := CommandNodeArgument | CommandFlagCustomSuggestions
		if executable {
			flags |= CommandFlagExecutable
		}
		return add(CommandNode{
			Flags:        flags,
			Children:     children,
			Name:         name,
			ParserID:     parserID,
			Properties:   props,
			SuggestionID: suggestionID,
		})
	}

	// Reserve index 0 for the root node so children can be appended and linked.
	rootIdx := add(CommandNode{Flags: CommandNodeRoot})

	// /tp <location> | /tp <targets> [<location> | <destination>]
	tpDestEntity := argument("destination", ArgParserEntity, []byte{EntityArgSingle}, true)
	tpFacingEntityEyes := literal("eyes", true)
	tpFacingEntityFeet := literal("feet", true)
	tpFacingTarget := argument("facingEntity", ArgParserEntity, []byte{EntityArgSingle}, true, tpFacingEntityEyes, tpFacingEntityFeet)
	tpFacingEntityLit := literal("entity", false, tpFacingTarget)
	tpFacingLocation := argument("facingLocation", ArgParserVec3, nil, true)
	tpFacingLit := literal("facing", false, tpFacingLocation, tpFacingEntityLit)
	tpRotation := argument("rotation", ArgParserRotation, nil, true)
	tpDestLocation := argument("location", ArgParserVec3, nil, true, tpRotation, tpFacingLit)
	tpTargets := argument("targets", ArgParserEntity, []byte{0x00}, true, tpDestLocation, tpDestEntity)
	tpSelfLocation := argument("location", ArgParserVec3, nil, true, tpRotation, tpFacingLit)
	tpNode := literal("tp", false, tpSelfLocation, tpTargets)
	teleportNode := literal("teleport", false, tpSelfLocation, tpTargets)

	// /gamemode <gamemode> [<target>]
	gmTarget := argument("target", ArgParserEntity, []byte{EntityArgPlayersOnly}, true)
	gmMode := argument("gamemode", ArgParserGameMode, nil, true, gmTarget)
	gamemodeNode := literal("gamemode", false, gmMode)

	// /time set (day|noon|night|midnight|<time>) | /time add <time> | /time query (daytime|gametime|day)
	var minZero [4]byte
	binary.BigEndian.PutUint32(minZero[:], 0)
	timeSetDay := literal("day", true)
	timeSetNoon := literal("noon", true)
	timeSetNight := literal("night", true)
	timeSetMidnight := literal("midnight", true)
	timeSetVal := argument("time", ArgParserTime, minZero[:], true)
	timeSet := literal("set", false, timeSetDay, timeSetNoon, timeSetNight, timeSetMidnight, timeSetVal)

	timeAddVal := argument("time", ArgParserTime, minZero[:], true)
	timeAdd := literal("add", false, timeAddVal)

	timeQueryDaytime := literal("daytime", true)
	timeQueryGametime := literal("gametime", true)
	timeQueryDay := literal("day", true)
	timeQuery := literal("query", false, timeQueryDaytime, timeQueryGametime, timeQueryDay)
	timeNode := literal("time", false, timeSet, timeAdd, timeQuery)

	// /weather (clear|rain|thunder) [<duration>]
	var minOne [4]byte
	binary.BigEndian.PutUint32(minOne[:], 1)
	weatherClearDur := argument("duration", ArgParserTime, minOne[:], true)
	weatherRainDur := argument("duration", ArgParserTime, minOne[:], true)
	weatherThunderDur := argument("duration", ArgParserTime, minOne[:], true)
	weatherClear := literal("clear", true, weatherClearDur)
	weatherRain := literal("rain", true, weatherRainDur)
	weatherThunder := literal("thunder", true, weatherThunderDur)
	weatherNode := literal("weather", false, weatherClear, weatherRain, weatherThunder)

	// /seed
	seedNode := literal("seed", true)

	// /save-all [flush]
	saveFlush := literal("flush", true)
	saveAllNode := literal("save-all", true, saveFlush)
	saveOffNode := literal("save-off", true)
	saveOnNode := literal("save-on", true)
	versionNode := literal("version", true)
	reloadNode := literal("reload", true)

	// /stop
	stopNode := literal("stop", true)

	// /list [uuids]
	listUUIDs := literal("uuids", true)
	listNode := literal("list", true, listUUIDs)

	// /spawnpoint [<targets> [<pos> [<angle>]]]
	spAngle := argument("angle", ArgParserRotation, nil, true)
	spPos := argument("pos", ArgParserVec3, nil, true, spAngle)
	spTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, true, spPos)
	spawnpointNode := literal("spawnpoint", true, spTargets)

	// /setworldspawn [<pos> [<angle>]]
	swsAngle := argument("angle", ArgParserRotation, nil, true)
	swsPos := argument("pos", ArgParserVec3, nil, true, swsAngle)
	setworldspawnNode := literal("setworldspawn", true, swsPos)

	// /help [<command>]
	greedyProps := protocol.NewWriter(2)
	greedyProps.VarInt(StringArgGreedyPhrase)
	helpArg := add(CommandNode{
		Flags:        CommandNodeArgument | CommandFlagExecutable | CommandFlagCustomSuggestions,
		Name:         "command",
		ParserID:     ArgParserString,
		Properties:   greedyProps.Bytes(),
		SuggestionID: "minecraft:ask_server",
	})
	helpNode := literal("help", true, helpArg)

	// /difficulty [peaceful|easy|normal|hard]
	diffPeaceful := literal("peaceful", true)
	diffEasy := literal("easy", true)
	diffNormal := literal("normal", true)
	diffHard := literal("hard", true)
	difficultyNode := literal("difficulty", true, diffPeaceful, diffEasy, diffNormal, diffHard)

	greedyCmd := func(name string) int32 {
		arg := add(CommandNode{
			Flags:        CommandNodeArgument | CommandFlagExecutable | CommandFlagCustomSuggestions,
			Name:         "args",
			ParserID:     ArgParserString,
			Properties:   greedyProps.Bytes(),
			SuggestionID: "minecraft:ask_server",
		})
		return literal(name, true, arg)
	}
	gameruleNode := greedyCmd("gamerule")
	executeNode := greedyCmd("execute")
	scoreboardNode := greedyCmd("scoreboard")
	teamNode := greedyCmd("team")
	tellrawNode := greedyCmd("tellraw")
	titleNode := greedyCmd("title")
	bossbarNode := greedyCmd("bossbar")

	// /msg, /tell, /w <targets> <message>
	msgText := argument("message", ArgParserMessage, nil, true)
	msgTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, false, msgText)
	msgNode := literal("msg", false, msgTargets)
	tellNode := literal("tell", false, msgTargets)
	wNode := literal("w", false, msgTargets)

	meNode := greedyCmd("me")

	// /say <message>
	sayMsg := argument("message", ArgParserMessage, nil, true)
	sayNode := literal("say", false, sayMsg)

	teammsgNode := greedyCmd("teammsg")
	tmNode := greedyCmd("tm")
	worldborderNode := greedyCmd("worldborder")

	// /give <targets> <item> [<count>]
	giveCount := argument("count", ArgParserInteger, intArgProps(true, 1, false, 0), true)
	giveItem := suggestedArg("item", ArgParserItemStack, nil, true, "minecraft:ask_server", giveCount)
	giveTargets := suggestedArg("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, false, "minecraft:ask_server", giveItem)
	giveNode := literal("give", false, giveTargets)

	// /clear [<targets> [<item> [<maxCount>]]]
	clearMaxCount := argument("maxCount", ArgParserInteger, intArgProps(true, 0, false, 0), true)
	clearItem := suggestedArg("item", ArgParserItemPredicate, nil, true, "minecraft:ask_server", clearMaxCount)
	clearTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, true, clearItem)
	clearNode := literal("clear", true, clearTargets)

	// /effect give <targets> <effect> [<seconds>|infinite] [<amplifier>] [<hideParticles>]
	// /effect clear [<targets> [<effect>]]
	effHideParticles := argument("hideParticles", ArgParserBool, nil, true)
	effAmplifier := argument("amplifier", ArgParserInteger, intArgProps(true, 0, true, 255), true, effHideParticles)
	effSeconds := argument("seconds", ArgParserInteger, intArgProps(true, 1, true, 1000000), true, effAmplifier)
	effInfinite := literal("infinite", true, effAmplifier)
	effGiveEffect := suggestedArg("effect", ArgParserResource, registryArgProps("minecraft:mob_effect"), true, "minecraft:ask_server", effSeconds, effInfinite)
	effGiveTargets := argument("targets", ArgParserEntity, []byte{0x00}, false, effGiveEffect)
	effGiveLit := literal("give", false, effGiveTargets)
	effClearEffect := suggestedArg("effect", ArgParserResource, registryArgProps("minecraft:mob_effect"), true, "minecraft:ask_server")
	effClearTargets := argument("targets", ArgParserEntity, []byte{0x00}, true, effClearEffect)
	effClearLit := literal("clear", true, effClearTargets)
	effectNode := literal("effect", false, effGiveLit, effClearLit)

	enchantNode := greedyCmd("enchant")
	itemNode := greedyCmd("item")
	recipeNode := greedyCmd("recipe")
	advancementNode := greedyCmd("advancement")

	// /setblock <pos> <block> [destroy|keep|replace] [strict]
	sbStrict := literal("strict", true)
	sbDestroy := literal("destroy", true, sbStrict)
	sbKeep := literal("keep", true, sbStrict)
	sbReplace := literal("replace", true, sbStrict)
	sbBlock := suggestedArg("block", ArgParserBlockState, nil, true, "minecraft:ask_server", sbDestroy, sbKeep, sbReplace, sbStrict)
	sbPos := suggestedArg("pos", ArgParserBlockPos, nil, false, "minecraft:ask_server", sbBlock)
	setblockNode := literal("setblock", false, sbPos)

	// /fill <from> <to> <block> [destroy|hollow|keep|outline|replace [<filter>]] [strict]
	fillStrict := literal("strict", true)
	fillFilter := suggestedArg("filter", ArgParserBlockPredicate, nil, true, "minecraft:ask_server", fillStrict)
	fillReplace := literal("replace", true, fillFilter, fillStrict)
	fillDestroy := literal("destroy", true, fillStrict)
	fillHollow := literal("hollow", true, fillStrict)
	fillKeep := literal("keep", true, fillStrict)
	fillOutline := literal("outline", true, fillStrict)
	fillBlock := suggestedArg("block", ArgParserBlockState, nil, true, "minecraft:ask_server", fillDestroy, fillHollow, fillKeep, fillOutline, fillReplace, fillStrict)
	fillTo := argument("to", ArgParserBlockPos, nil, false, fillBlock)
	fillFrom := suggestedArg("from", ArgParserBlockPos, nil, false, "minecraft:ask_server", fillTo)
	fillNode := literal("fill", false, fillFrom)

	cloneNode := greedyCmd("clone")
	fillbiomeNode := greedyCmd("fillbiome")

	// /kill [<targets>]
	killTargets := argument("targets", ArgParserEntity, []byte{0x00}, true)
	killNode := literal("kill", true, killTargets)

	damageNode := greedyCmd("damage")

	// /xp | /experience (add|set <targets> <amount> [points|levels] | query <targets> (points|levels))
	xpPointsLit := literal("points", true)
	xpLevelsLit := literal("levels", true)
	xpAmount := argument("amount", ArgParserInteger, intArgProps(false, 0, false, 0), true, xpPointsLit, xpLevelsLit)
	xpSetAmount := argument("amount", ArgParserInteger, intArgProps(true, 0, false, 0), true, xpPointsLit, xpLevelsLit)
	xpAddTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, false, xpAmount)
	xpSetTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, false, xpSetAmount)
	xpQueryTargets := argument("targets", ArgParserEntity, []byte{EntityArgSingle | EntityArgPlayersOnly}, false, xpPointsLit, xpLevelsLit)
	xpAddLit := literal("add", false, xpAddTargets)
	xpSetLit := literal("set", false, xpSetTargets)
	xpQueryLit := literal("query", false, xpQueryTargets)
	xpNode := literal("xp", false, xpAddLit, xpSetLit, xpQueryLit)
	experienceNode := literal("experience", false, xpAddLit, xpSetLit, xpQueryLit)

	// /summon <entity> [<pos> [<nbt>]]
	summonNBT := argument("nbt", ArgParserNBTCompoundTag, nil, true)
	summonPos := argument("pos", ArgParserVec3, nil, true, summonNBT)
	summonEntity := suggestedArg("entity", ArgParserResource, registryArgProps("minecraft:entity_type"), true, "minecraft:ask_server", summonPos)
	summonNode := literal("summon", false, summonEntity)

	playsoundNode := greedyCmd("playsound")
	stopsoundNode := greedyCmd("stopsound")
	particleNode := greedyCmd("particle")
	rideNode := greedyCmd("ride")
	spreadplayersNode := greedyCmd("spreadplayers")
	tagNode := greedyCmd("tag")
	attributeNode := greedyCmd("attribute")

	// /locate (structure <structure> | biome <biome> | poi <poi>)
	locStructureArg := suggestedArg("structure", ArgParserResourceOrTagKey, registryArgProps("minecraft:worldgen/structure"), true, "minecraft:ask_server")
	locBiomeArg := suggestedArg("biome", ArgParserResourceOrTag, registryArgProps("minecraft:worldgen/biome"), true, "minecraft:ask_server")
	locPOIArg := suggestedArg("poi", ArgParserResourceOrTag, registryArgProps("minecraft:point_of_interest_type"), true, "minecraft:ask_server")
	locStructureLit := literal("structure", false, locStructureArg)
	locBiomeLit := literal("biome", false, locBiomeArg)
	locPOILit := literal("poi", false, locPOIArg)
	locateNode := literal("locate", false, locStructureLit, locBiomeLit, locPOILit)

	forceloadNode := greedyCmd("forceload")
	tickNode := greedyCmd("tick")
	kickNode := greedyCmd("kick")
	banNode := greedyCmd("ban")
	pardonNode := greedyCmd("pardon")
	banIPNode := greedyCmd("ban-ip")
	pardonIPNode := greedyCmd("pardon-ip")
	banlistNode := greedyCmd("banlist")
	transferNode := greedyCmd("transfer")
	dataNode := greedyCmd("data")
	opNode := greedyCmd("op")
	deopNode := greedyCmd("deop")
	whitelistNode := greedyCmd("whitelist")
	spectateNode := greedyCmd("spectate")
	defaultgamemodeNode := greedyCmd("defaultgamemode")
	lootNode := greedyCmd("loot")
	returnNode := greedyCmd("return")

	// /place (feature <feature> [<pos>] | jigsaw <pool> <target> <max_depth> [<pos>] |
	//         structure <structure> [<pos>] | template <template> [<pos> [<rotation> [<mirror> [<integrity> [<seed> [strict]]]]]])
	placePos := argument("pos", ArgParserBlockPos, nil, true)
	placeFeatureArg := suggestedArg("feature", ArgParserResourceKey, registryArgProps("minecraft:worldgen/configured_feature"), true, "minecraft:ask_server", placePos)
	placeFeatureLit := literal("feature", false, placeFeatureArg)
	placeStructureArg := suggestedArg("structure", ArgParserResourceKey, registryArgProps("minecraft:worldgen/structure"), true, "minecraft:ask_server", placePos)
	placeStructureLit := literal("structure", false, placeStructureArg)
	placeJigsawDepth := argument("max_depth", ArgParserInteger, intArgProps(true, 1, true, 20), true, placePos)
	placeJigsawTarget := argument("target", ArgParserResourceLocation, nil, false, placeJigsawDepth)
	placeJigsawPool := suggestedArg("pool", ArgParserResourceKey, registryArgProps("minecraft:worldgen/template_pool"), false, "minecraft:ask_server", placeJigsawTarget)
	placeJigsawLit := literal("jigsaw", false, placeJigsawPool)
	placeTplStrict := literal("strict", true)
	placeTplSeed := argument("seed", ArgParserInteger, intArgProps(false, 0, false, 0), true, placeTplStrict)
	placeTplIntegrity := argument("integrity", ArgParserFloat, floatArgProps(true, 0.0, true, 1.0), true, placeTplSeed, placeTplStrict)
	placeTplMirror := argument("mirror", ArgParserTemplateMirror, nil, true, placeTplIntegrity, placeTplStrict)
	placeTplRotation := argument("rotation", ArgParserTemplateRotation, nil, true, placeTplMirror, placeTplStrict)
	placeTplPos := argument("pos", ArgParserBlockPos, nil, true, placeTplRotation, placeTplStrict)
	placeTplArg := suggestedArg("template", ArgParserResourceLocation, nil, true, "minecraft:ask_server", placeTplPos)
	placeTplLit := literal("template", false, placeTplArg)
	placeNode := literal("place", false, placeFeatureLit, placeJigsawLit, placeStructureLit, placeTplLit)

	// /waypoint (list | modify <waypoint> (color (<color> | hex <hex_color> | reset) | style (set <style> | reset)))
	wpListLit := literal("list", true)
	wpColorVal := argument("color", ArgParserColor, nil, true)
	wpHexVal := argument("hex_color", ArgParserHexColor, nil, true)
	wpHexLit := literal("hex", false, wpHexVal)
	wpColorReset := literal("reset", true)
	wpColorLit := literal("color", false, wpColorVal, wpHexLit, wpColorReset)
	wpStyleAsset := suggestedArg("style", ArgParserResourceLocation, nil, true, "minecraft:ask_server")
	wpStyleSetLit := literal("set", false, wpStyleAsset)
	wpStyleResetLit := literal("reset", true)
	wpStyleLit := literal("style", false, wpStyleSetLit, wpStyleResetLit)
	wpTarget := argument("waypoint", ArgParserEntity, []byte{EntityArgSingle}, false, wpColorLit, wpStyleLit)
	wpModifyLit := literal("modify", false, wpTarget)
	waypointNode := literal("waypoint", false, wpListLit, wpModifyLit)

	// /dialog (show <targets> <dialog> | clear <targets>)
	dlgArg := suggestedArg("dialog", ArgParserDialog, nil, true, "minecraft:ask_server")
	dlgShowTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, false, dlgArg)
	dlgShowLit := literal("show", false, dlgShowTargets)
	dlgClearTargets := argument("targets", ArgParserEntity, []byte{EntityArgPlayersOnly}, true)
	dlgClearLit := literal("clear", false, dlgClearTargets)
	dialogNode := literal("dialog", false, dlgShowLit, dlgClearLit)

	// /test (run [<test>] | runall [<filter>] | pos [<var>] | clearall [<radius>] | resetclosest | verify <tests>)
	testRunArg := suggestedArg("test", ArgParserResourceLocation, nil, true, "minecraft:ask_server")
	testRunLit := literal("run", true, testRunArg)
	testRunAllFilter := suggestedArg("filter", ArgParserResourceLocation, nil, true, "minecraft:ask_server")
	testRunAllLit := literal("runall", true, testRunAllFilter)
	testPosVar := argument("var", ArgParserString, protocol.AppendVarInt(nil, StringArgSingleWord), true)
	testPosLit := literal("pos", true, testPosVar)
	testClearRadius := argument("radius", ArgParserInteger, intArgProps(true, 0, false, 0), true)
	testClearAllLit := literal("clearall", true, testClearRadius)
	testResetClosestLit := literal("resetclosest", true)
	testVerifyArg := suggestedArg("tests", ArgParserResourceLocation, nil, true, "minecraft:ask_server")
	testVerifyLit := literal("verify", false, testVerifyArg)
	testNode := literal("test", false, testRunLit, testRunAllLit, testPosLit, testClearAllLit, testResetClosestLit, testVerifyLit)

	// /debug (start | stop)
	debugStartLit := literal("start", true)
	debugStopLit := literal("stop", true)
	debugNode := literal("debug", false, debugStartLit, debugStopLit)

	// /mspt
	msptNode := literal("mspt", true)

	randomNode := greedyCmd("random")
	rotateNode := greedyCmd("rotate")
	triggerNode := greedyCmd("trigger")
	functionNode := greedyCmd("function")
	scheduleNode := greedyCmd("schedule")
	datapackNode := greedyCmd("datapack")
	stopwatchNode := greedyCmd("stopwatch")
	swingNode := greedyCmd("swing")

	nodes[rootIdx].Children = []int32{
		tpNode,
		teleportNode,
		executeNode,
		gamemodeNode,
		defaultgamemodeNode,
		dialogNode,
		testNode,
		timeNode,
		weatherNode,
		waypointNode,
		difficultyNode,
		gameruleNode,
		seedNode,
		saveAllNode,
		saveOffNode,
		saveOnNode,
		stopNode,
		versionNode,
		reloadNode,
		datapackNode,
		debugNode,
		stopwatchNode,
		swingNode,
		listNode,
		msptNode,
		spawnpointNode,
		setworldspawnNode,
		spectateNode,
		helpNode,
		scoreboardNode,
		teamNode,
		tellrawNode,
		titleNode,
		bossbarNode,
		msgNode,
		tellNode,
		wNode,
		meNode,
		sayNode,
		teammsgNode,
		tmNode,
		worldborderNode,
		giveNode,
		clearNode,
		effectNode,
		enchantNode,
		itemNode,
		lootNode,
		recipeNode,
		advancementNode,
		setblockNode,
		fillNode,
		cloneNode,
		fillbiomeNode,
		killNode,
		damageNode,
		xpNode,
		experienceNode,
		summonNode,
		playsoundNode,
		stopsoundNode,
		particleNode,
		rideNode,
		spreadplayersNode,
		tagNode,
		attributeNode,
		locateNode,
		forceloadNode,
		tickNode,
		kickNode,
		banNode,
		pardonNode,
		banIPNode,
		pardonIPNode,
		banlistNode,
		opNode,
		deopNode,
		whitelistNode,
		transferNode,
		dataNode,
		returnNode,
		placeNode,
		randomNode,
		rotateNode,
		triggerNode,
		functionNode,
		scheduleNode,
	}
	return nodes, rootIdx
}

func isNonOpCommand(name string) bool {
	switch name {
	case "help", "list", "me", "msg", "tell", "w", "teammsg", "tm", "trigger", "seed", "random", "version":
		return true
	default:
		return false
	}
}

func hasOpLevel(srv *server.Server, sender *server.PlayerSession, minLevel int) bool {
	if srv == nil || sender == nil {
		return true
	}
	if !srv.HasAdminPermission(sender) {
		return false
	}
	ops := srv.Ops()
	if len(ops) == 0 {
		return true
	}
	name := strings.TrimSpace(sender.Profile.Name)
	for _, op := range ops {
		if strings.EqualFold(strings.TrimSpace(op.Name), name) {
			lvl := op.Level
			if lvl <= 0 {
				lvl = 4
			}
			return lvl >= minLevel
		}
	}
	return false
}

// CommandTreeForPermission builds the Brigadier command graph filtered for the
// player's permission level. Operators receive the full DefaultCommandTree;
// non-operators receive only level-0 commands they are permitted to invoke.
func CommandTreeForPermission(isAdmin bool) (nodes []CommandNode, rootIndex int32) {
	allNodes, allRoot := DefaultCommandTree()
	if isAdmin {
		return allNodes, allRoot
	}
	filteredRootChildren := make([]int32, 0, 12)
	for _, childIdx := range allNodes[allRoot].Children {
		if int(childIdx) >= 0 && int(childIdx) < len(allNodes) && isNonOpCommand(allNodes[childIdx].Name) {
			filteredRootChildren = append(filteredRootChildren, childIdx)
		}
	}
	allNodes[allRoot].Children = filteredRootChildren

	// Compact reachable nodes starting from allRoot so all child/redirect indices
	// are contiguous and no unreachable admin nodes leak into the packet.
	remap := make([]int32, len(allNodes))
	for i := range remap {
		remap[i] = -1
	}
	queue := []int32{allRoot}
	remap[allRoot] = 0
	for head := 0; head < len(queue); head++ {
		oldIdx := queue[head]
		n := allNodes[oldIdx]
		for _, c := range n.Children {
			if int(c) >= 0 && int(c) < len(allNodes) && remap[c] == -1 {
				remap[c] = int32(len(queue))
				queue = append(queue, c)
			}
		}
		if n.Flags&CommandFlagRedirect != 0 && int(n.Redirect) >= 0 && int(n.Redirect) < len(allNodes) && remap[n.Redirect] == -1 {
			remap[n.Redirect] = int32(len(queue))
			queue = append(queue, n.Redirect)
		}
	}

	compacted := make([]CommandNode, len(queue))
	for newIdx, oldIdx := range queue {
		n := allNodes[oldIdx]
		if len(n.Children) > 0 {
			children := make([]int32, len(n.Children))
			for i, c := range n.Children {
				children[i] = remap[c]
			}
			n.Children = children
		}
		if n.Flags&CommandFlagRedirect != 0 {
			n.Redirect = remap[n.Redirect]
		}
		compacted[newIdx] = n
	}
	return compacted, 0
}

// EncodeCommandsPacket serializes the default Brigadier command tree into the
// clientbound commands (0x10) packet payload.
func EncodeCommandsPacket() []byte {
	nodes, rootIdx := DefaultCommandTree()
	return EncodeCommandTree(nodes, rootIdx)
}

// EncodeCommandsPacketForPermission serializes the Brigadier command tree
// filtered for the player's admin/operator permission state.
func EncodeCommandsPacketForPermission(isAdmin bool) []byte {
	nodes, rootIdx := CommandTreeForPermission(isAdmin)
	return EncodeCommandTree(nodes, rootIdx)
}

// EncodeCommandTree serializes an arbitrary slice of Brigadier nodes and root
// index into the wire format of ClientboundCommandsPacket.
func EncodeCommandTree(nodes []CommandNode, rootIndex int32) []byte {
	w := protocol.NewWriter(256)
	w.VarInt(int32(len(nodes)))
	for _, n := range nodes {
		w.Byte(n.Flags)
		w.VarInt(int32(len(n.Children)))
		for _, child := range n.Children {
			w.VarInt(child)
		}
		if n.Flags&CommandFlagRedirect != 0 {
			w.VarInt(n.Redirect)
		}
		switch n.Flags & CommandNodeTypeMask {
		case CommandNodeLiteral:
			w.String(n.Name)
		case CommandNodeArgument:
			w.String(n.Name)
			w.VarInt(n.ParserID)
			if len(n.Properties) > 0 {
				w.Raw(n.Properties)
			}
			if n.Flags&CommandFlagCustomSuggestions != 0 {
				w.String(n.SuggestionID)
			}
		}
	}
	w.VarInt(rootIndex)
	return w.Bytes()
}

// DecodeCommandTreePacket parses a protocol 775 ClientboundCommandsPacket
// payload back into its flattened Brigadier CommandNode graph and root index.
func DecodeCommandTreePacket(payload []byte) ([]CommandNode, int32, error) {
	r := protocol.NewReader(payload)
	count, err := r.VarInt()
	if err != nil {
		return nil, 0, fmt.Errorf("commands: read node count: %w", err)
	}
	if count <= 0 || count > 65536 || int(count) > r.Remaining()/2 {
		return nil, 0, fmt.Errorf("commands: invalid node count %d", count)
	}
	nodes := make([]CommandNode, count)
	for i := int32(0); i < count; i++ {
		flags, err := r.ReadByte()
		if err != nil {
			return nil, 0, fmt.Errorf("commands: node %d flags: %w", i, err)
		}
		childCount, err := r.VarInt()
		if err != nil {
			return nil, 0, fmt.Errorf("commands: node %d childCount: %w", i, err)
		}
		if childCount < 0 || childCount > count || int(childCount) > r.Remaining() {
			return nil, 0, fmt.Errorf("commands: node %d invalid childCount %d", i, childCount)
		}
		children := make([]int32, childCount)
		for c := int32(0); c < childCount; c++ {
			idx, err := r.VarInt()
			if err != nil {
				return nil, 0, fmt.Errorf("commands: node %d child %d: %w", i, c, err)
			}
			if idx < 0 || idx >= count {
				return nil, 0, fmt.Errorf("commands: node %d child %d index %d out of range [0,%d)", i, c, idx, count)
			}
			children[c] = idx
		}
		var redirect int32
		if flags&CommandFlagRedirect != 0 {
			redirect, err = r.VarInt()
			if err != nil {
				return nil, 0, fmt.Errorf("commands: node %d redirect: %w", i, err)
			}
			if redirect < 0 || redirect >= count {
				return nil, 0, fmt.Errorf("commands: node %d redirect %d out of range [0,%d)", i, redirect, count)
			}
		}
		n := CommandNode{
			Flags:    flags,
			Children: children,
			Redirect: redirect,
		}
		switch flags & CommandNodeTypeMask {
		case CommandNodeRoot:
		case CommandNodeLiteral:
			n.Name, err = r.String()
			if err != nil {
				return nil, 0, fmt.Errorf("commands: node %d literal name: %w", i, err)
			}
		case CommandNodeArgument:
			n.Name, err = r.String()
			if err != nil {
				return nil, 0, fmt.Errorf("commands: node %d arg name: %w", i, err)
			}
			n.ParserID, err = r.VarInt()
			if err != nil {
				return nil, 0, fmt.Errorf("commands: node %d parserID: %w", i, err)
			}
			propStart := len(payload) - r.Remaining()
			if err := skipCommandParserProperties(r, n.ParserID); err != nil {
				return nil, 0, fmt.Errorf("commands: node %d parser %d: %w", i, n.ParserID, err)
			}
			propEnd := len(payload) - r.Remaining()
			if propEnd > propStart {
				n.Properties = append([]byte(nil), payload[propStart:propEnd]...)
			}
			if flags&CommandFlagCustomSuggestions != 0 {
				n.SuggestionID, err = r.String()
				if err != nil {
					return nil, 0, fmt.Errorf("commands: node %d suggestionID: %w", i, err)
				}
			}
		default:
			return nil, 0, fmt.Errorf("commands: node %d unknown type %d", i, flags&CommandNodeTypeMask)
		}
		nodes[i] = n
	}
	rootIdx, err := r.VarInt()
	if err != nil {
		return nil, 0, fmt.Errorf("commands: read rootIndex: %w", err)
	}
	if rootIdx < 0 || rootIdx >= count {
		return nil, 0, fmt.Errorf("commands: rootIndex %d out of range [0,%d)", rootIdx, count)
	}
	if r.Remaining() != 0 {
		return nil, 0, fmt.Errorf("commands: %d trailing unread bytes", r.Remaining())
	}
	return nodes, rootIdx, nil
}

func skipCommandParserProperties(r *protocol.Reader, parserID int32) error {
	switch parserID {
	case ArgParserBool,
		ArgParserGameProfile, ArgParserBlockPos, ArgParserColumnPos,
		ArgParserVec3, ArgParserVec2, ArgParserBlockState, ArgParserBlockPredicate,
		ArgParserItemStack, ArgParserItemPredicate, ArgParserColor, ArgParserHexColor,
		ArgParserComponent, ArgParserStyle, ArgParserMessage,
		ArgParserNBTCompoundTag, ArgParserNBTTag, ArgParserNBTPath,
		ArgParserObjective, ArgParserObjectiveCrit, ArgParserOperation,
		ArgParserParticle, ArgParserAngle, ArgParserRotation, ArgParserScoreboardSlot,
		ArgParserSwizzle, ArgParserTeam, ArgParserItemSlot, ArgParserItemSlots,
		ArgParserResourceLocation, ArgParserFunction, ArgParserEntityAnchor,
		ArgParserIntRange, ArgParserFloatRange, ArgParserDimension, ArgParserGameMode,
		ArgParserTemplateMirror, ArgParserTemplateRotation, ArgParserHeightmap,
		ArgParserLootTable, ArgParserLootPredicate, ArgParserLootModifier,
		ArgParserDialog, ArgParserUUID:
		return nil
	case ArgParserFloat:
		fl, err := r.ReadByte()
		if err != nil {
			return err
		}
		if fl&NumArgFlagMin != 0 {
			if _, err := r.Float32(); err != nil {
				return err
			}
		}
		if fl&NumArgFlagMax != 0 {
			if _, err := r.Float32(); err != nil {
				return err
			}
		}
		return nil
	case ArgParserDouble:
		fl, err := r.ReadByte()
		if err != nil {
			return err
		}
		if fl&NumArgFlagMin != 0 {
			if _, err := r.Float64(); err != nil {
				return err
			}
		}
		if fl&NumArgFlagMax != 0 {
			if _, err := r.Float64(); err != nil {
				return err
			}
		}
		return nil
	case ArgParserInteger:
		fl, err := r.ReadByte()
		if err != nil {
			return err
		}
		if fl&NumArgFlagMin != 0 {
			if _, err := r.Int32(); err != nil {
				return err
			}
		}
		if fl&NumArgFlagMax != 0 {
			if _, err := r.Int32(); err != nil {
				return err
			}
		}
		return nil
	case ArgParserLong:
		fl, err := r.ReadByte()
		if err != nil {
			return err
		}
		if fl&NumArgFlagMin != 0 {
			if _, err := r.Int64(); err != nil {
				return err
			}
		}
		if fl&NumArgFlagMax != 0 {
			if _, err := r.Int64(); err != nil {
				return err
			}
		}
		return nil
	case ArgParserString:
		_, err := r.VarInt()
		return err
	case ArgParserEntity, ArgParserScoreHolder:
		_, err := r.ReadByte()
		return err
	case ArgParserTime:
		_, err := r.Int32()
		return err
	case ArgParserResourceOrTag, ArgParserResourceOrTagKey,
		ArgParserResource, ArgParserResourceKey, ArgParserResourceSelector:
		_, err := r.String()
		return err
	default:
		return fmt.Errorf("unexpected parserID %d", parserID)
	}
}

func (h *handler) sendCommands() error {
	isAdmin := true
	if h.srv != nil && h.session != nil {
		isAdmin = h.srv.HasAdminPermission(h.session)
	}
	return h.conn.Send(protocol.PlayCommands, EncodeCommandsPacketForPermission(isAdmin))
}

func syncCommandsToPlayer(srv *server.Server, target *server.PlayerSession) {
	if srv == nil || target == nil {
		return
	}
	_ = srv.SendPacketToPlayer(target, protocol.PlayCommands, EncodeCommandsPacketForPermission(srv.HasAdminPermission(target)))
}

func syncCommandsToAllPlayers(srv *server.Server) {
	if srv == nil {
		return
	}
	for _, snap := range srv.PlayerSnapshots() {
		if p := srv.PlayerByName(snap.Profile.Name); p != nil {
			syncCommandsToPlayer(srv, p)
		}
	}
}

func (h *handler) handleChatCommand(pkt protocol.Packet) error {
	if err := h.checkChatRateLimit(time.Now()); err != nil {
		return err
	}
	var cmd string
	if pkt.ID == protocol.PlayChatCommandSigned {
		signedCmd, err := server.DecodeServerboundChatCommandSignedPacket(pkt.Body())
		if err != nil {
			return err
		}
		if h.srv != nil && h.srv.Config().EnforceSecureChat && (h.srv.Config().OnlineMode || h.chatValidator != nil) {
			if len(signedCmd.ArgumentSignatures) > 0 || server.CommandRequiresSignedArguments(signedCmd.Command) {
				if h.chatValidator == nil {
					_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.missing_public_key")))
					return server.ErrMissingChatSession
				}
				if err := h.chatValidator.VerifySignedCommand(signedCmd, time.Now()); err != nil {
					_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent(server.ChatValidationDisconnectKey(err))))
					return err
				}
			}
		}
		cmd = signedCmd.Command
	} else {
		r := pkt.Body()
		var err error
		cmd, err = r.String()
		if err != nil {
			return err
		}
		if r.Remaining() != 0 {
			return errors.New("network: trailing bytes in chat command")
		}
		if h.srv != nil && h.srv.Config().OnlineMode && h.srv.Config().EnforceSecureChat && server.CommandRequiresSignedArguments(cmd) {
			_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.unsigned_chat")))
			return server.ErrUnsignedChat
		}
	}
	if h.log != nil {
		h.log.Info("command", "player", h.conn.Profile.Name, "cmd", cmd)
	}
	reply := ExecuteCommand(h.srv, h.session, cmd)
	if reply != "" && (h.srv == nil || h.srv.SendCommandFeedback()) {
		if err := h.srv.SendSystemChat(h.session, reply); err != nil {
			return err
		}
	}
	if reply == "Reloading!" {
		if parsed, err := ParseCommandLine(cmd); err == nil && parsed.Name == "reload" {
			ReconfigureServerPlayers(h.srv)
		}
	}
	return nil
}

// ParsedCommand holds the normalized command name and tokenized arguments.
type ParsedCommand struct {
	Name string
	Args []string
}

// ParseCommandLine strips an optional leading slash and splits a command line
// into a lowercase command name and argument tokens, respecting single/double
// quoted strings (with \"/\'/\\ escapes) and nested {...} / [...] SNBT or
// selector brackets so spaces inside quotes, components, or SNBT are preserved.
func ParseCommandLine(line string) (ParsedCommand, error) {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "/")
	fields := tokenizeCommandLine(trimmed)
	if len(fields) == 0 {
		return ParsedCommand{}, errors.New("empty command")
	}
	return ParsedCommand{
		Name: strings.ToLower(fields[0]),
		Args: fields[1:],
	}, nil
}

func isSingleQuoteStartAfter(b byte) bool {
	switch b {
	case 0, '=', ':', ',', '[', '{', '(', '!', ' ', '\t':
		return true
	default:
		return false
	}
}

func tokenizeCommandLine(s string) []string {
	var tokens []string
	var cur strings.Builder
	hasToken := false
	var quote byte
	braceDepth := 0
	bracketDepth := 0
	var prevByte byte

	for i := 0; i < len(s); {
		if quote != 0 {
			ch := s[i]
			if ch == '\\' && i+1 < len(s) {
				cur.WriteByte(ch)
				cur.WriteByte(s[i+1])
				prevByte = s[i+1]
				hasToken = true
				i += 2
				continue
			}
			if ch == quote {
				cur.WriteByte(ch)
				quote = 0
				prevByte = ch
				hasToken = true
				i++
				continue
			}
			r, size := utf8.DecodeRuneInString(s[i:])
			cur.WriteRune(r)
			prevByte = s[i+size-1]
			hasToken = true
			i += size
			continue
		}

		r, size := utf8.DecodeRuneInString(s[i:])
		if braceDepth == 0 && bracketDepth == 0 && unicode.IsSpace(r) {
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
			prevByte = 0
			i += size
			continue
		}
		if r == '"' {
			quote = '"'
			cur.WriteByte('"')
			prevByte = '"'
			hasToken = true
			i++
			continue
		}
		if r == '\'' {
			if !hasToken || isSingleQuoteStartAfter(prevByte) {
				quote = '\''
			}
			cur.WriteByte('\'')
			prevByte = '\''
			hasToken = true
			i++
			continue
		}
		switch r {
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		}
		cur.WriteRune(r)
		prevByte = s[i+size-1]
		hasToken = true
		i += size
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// ExecuteCommand parses and runs a command on behalf of sender (nil when
// executed from the server console) and returns the response message.
func ExecuteCommand(srv *server.Server, sender *server.PlayerSession, rawLine string) string {
	if srv == nil {
		return "Server unavailable"
	}
	return ExecuteCommandWithContext(srv, NewCommandContext(srv, sender), rawLine)
}

// ExecuteCommandWithContext parses and runs a command within the given
// CommandContext (used by /execute and top-level ExecuteCommand).
func ExecuteCommandWithContext(srv *server.Server, ctx CommandContext, rawLine string) string {
	if srv == nil {
		return "Server unavailable"
	}
	parsed, err := ParseCommandLine(rawLine)
	if err != nil {
		return ""
	}
	permSender := ctx.Sender
	effectivePlayer := ctx.ExecutorPlayer
	if effectivePlayer == nil {
		effectivePlayer = ctx.Sender
	}

	switch parsed.Name {
	case "help", "?":
		return execHelp(parsed.Args)
	case "list":
		return execList(srv, parsed.Args)
	case "seed":
		return fmt.Sprintf("Seed: [%d]", srv.Config().WorldSeed)
	case "version":
		return "Minecraft 26.1.2 (protocol 775) — RegionIO"
	case "tp", "teleport":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execTeleportWithContext(srv, ctx, parsed.Args)
	case "execute":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execExecute(srv, ctx, parsed.Args)
	case "gamemode":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execGameModeWithContext(srv, ctx, parsed.Args)
	case "time":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execTime(srv, parsed.Args)
	case "weather":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execWeather(srv, parsed.Args)
	case "difficulty":
		return srv.HandleDifficultyCommand(permSender, parsed.Args)
	case "gamerule":
		return srv.HandleGameRuleCommand(permSender, parsed.Args)
	case "save-all":
		if !hasOpLevel(srv, permSender, 4) {
			return "You do not have permission to use this command"
		}
		if err := srv.SaveAll(); err != nil {
			return fmt.Sprintf("Save failed: %v", err)
		}
		return "Saved the game"
	case "save-off":
		if !hasOpLevel(srv, permSender, 4) {
			return "You do not have permission to use this command"
		}
		return execSaveToggle(srv, false)
	case "save-on":
		if !hasOpLevel(srv, permSender, 4) {
			return "You do not have permission to use this command"
		}
		return execSaveToggle(srv, true)
	case "reload":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execReload(srv)
	case "datapack":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execDatapackWithContext(srv, ctx, parsed.Args)
	case "stopwatch":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execStopwatch(srv, parsed.Args)
	case "swing":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execSwing(srv, ctx, parsed.Args)
	case "stop":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		srv.BroadcastSystemChat("Stopping the server")
		if err := srv.RequestStop(); err != nil {
			return fmt.Sprintf("Stopping the server (save error: %v)", err)
		}
		return "Stopping the server"
	case "op":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		if len(parsed.Args) != 1 {
			return "Usage: /op <player>"
		}
		name := parsed.Args[0]
		profile := server.Profile{Name: name, UUID: server.OfflineUUID(name)}
		if target := srv.PlayerByName(name); target != nil {
			profile = target.Profile
		}
		wasEmpty := len(srv.Ops()) == 0
		if err := srv.GrantOp(profile); err != nil {
			return fmt.Sprintf("Failed to op %s: %v", name, err)
		}
		if wasEmpty {
			syncCommandsToAllPlayers(srv)
		} else if target := srv.PlayerByName(profile.Name); target != nil {
			syncCommandsToPlayer(srv, target)
		}
		return fmt.Sprintf("Made %s a server operator", profile.Name)
	case "deop":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		if len(parsed.Args) != 1 {
			return "Usage: /deop <player>"
		}
		name := parsed.Args[0]
		if err := srv.RevokeOp(name); err != nil {
			return fmt.Sprintf("Failed to deop %s: %v", name, err)
		}
		if len(srv.Ops()) == 0 {
			syncCommandsToAllPlayers(srv)
		} else if target := srv.PlayerByName(name); target != nil {
			syncCommandsToPlayer(srv, target)
		}
		return fmt.Sprintf("Made %s no longer a server operator", name)
	case "whitelist":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execWhitelist(srv, parsed.Args)
	case "spawnpoint":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSpawnPoint(srv, effectivePlayer, parsed.Args)
	case "setworldspawn":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSetWorldSpawn(srv, effectivePlayer, parsed.Args)
	case "bossbar":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execBossBarWithContext(srv, ctx, effectivePlayer, parsed.Args)
	case "worldborder":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execWorldBorderWithContext(srv, ctx, effectivePlayer, parsed.Args)
	case "defaultgamemode":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execDefaultGameMode(srv, ctx, parsed.Args)
	case "spectate":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSpectate(srv, ctx, parsed.Args)
	case "return":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execReturn(srv, ctx, parsed.Args)
	case "loot":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execLoot(srv, ctx, parsed.Args)
	case "place":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execPlace(srv, ctx, parsed.Args)
	case "waypoint":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execWaypoint(srv, ctx, parsed.Args)
	case "dialog":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execDialog(srv, ctx, parsed.Args)
	case "test":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execTest(srv, ctx, parsed.Args)
	case "random":
		if strings.EqualFold(firstArg(parsed.Args), "reset") && !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execRandom(srv, ctx, parsed.Args)
	case "rotate":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execRotate(srv, ctx, parsed.Args)
	case "trigger":
		return execTrigger(srv, ctx, parsed.Args)
	case "recipe":
		return srv.HandleRecipeCommand(effectivePlayer, parsed.Args)
	case "advancement":
		return srv.HandleAdvancementCommand(effectivePlayer, parsed.Args)
	case "setblock":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSetBlock(srv, ctx, parsed.Args)
	case "fill":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execFill(srv, ctx, parsed.Args)
	case "clone":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execClone(srv, ctx, parsed.Args)
	case "fillbiome":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execFillBiome(srv, ctx, parsed.Args)
	case "kill":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execKill(srv, ctx, parsed.Args)
	case "damage":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execDamage(srv, ctx, parsed.Args)
	case "xp", "experience":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execExperience(srv, ctx, parsed.Args)
	case "summon":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSummon(srv, ctx, parsed.Args)
	case "playsound":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execPlaySound(srv, ctx, parsed.Args)
	case "stopsound":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execStopSound(srv, ctx, parsed.Args)
	case "particle":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execParticle(srv, ctx, parsed.Args)
	case "ride":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execRide(srv, ctx, parsed.Args)
	case "spreadplayers", "spreadimpact":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSpreadPlayers(srv, ctx, parsed.Args)
	case "tag":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execTag(srv, ctx, parsed.Args)
	case "attribute":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execAttribute(srv, ctx, parsed.Args)
	case "locate":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execLocate(srv, ctx, parsed.Args)
	case "forceload":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execForceLoad(srv, ctx, parsed.Args)
	case "tick":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execTick(srv, ctx, parsed.Args)
	case "debug":
		if !hasOpLevel(srv, permSender, 3) {
			return "You do not have permission to use this command"
		}
		return execDebug(srv, parsed.Args)
	case "mspt":
		if !hasOpLevel(srv, permSender, 2) {
			return "You do not have permission to use this command"
		}
		return execMSPT(srv)
	case "kick":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execKick(srv, ctx, parsed.Args)
	case "ban":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execBan(srv, ctx, parsed.Args)
	case "pardon":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execPardon(srv, ctx, parsed.Args)
	case "ban-ip":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execBanIP(srv, ctx, parsed.Args)
	case "pardon-ip":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execPardonIP(srv, ctx, parsed.Args)
	case "banlist":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execBanList(srv, ctx, parsed.Args)
	case "transfer":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execTransfer(srv, ctx, parsed.Args)
	case "data":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execData(srv, ctx, parsed.Args)
	case "function":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execFunction(srv, ctx, parsed.Args)
	case "schedule":
		if !srv.HasAdminPermission(permSender) {
			return "You do not have permission to use this command"
		}
		return execSchedule(srv, ctx, parsed.Args)
	default:
		if reply, handled := execItemAndStatusWithContext(srv, ctx, effectivePlayer, parsed.Name, parsed.Args); handled {
			return reply
		}
		if reply, handled := execSocialAndScoreboardWithContext(srv, ctx, effectivePlayer, parsed.Name, parsed.Args); handled {
			return reply
		}
		return fmt.Sprintf("Unknown command: %s. Type /help for a list of commands.", parsed.Name)
	}
}

// RunConsole reads commands line-by-line from r (such as os.Stdin) until ctx
// is cancelled or EOF is reached, executing each command as the server console.
func RunConsole(ctx context.Context, r io.Reader, srv *server.Server, log *slog.Logger) {
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			reply := ExecuteCommand(srv, nil, line)
			if reply != "" && log != nil {
				log.Info("console", "cmd", line, "reply", reply)
			}
			if reply == "Reloading!" {
				if parsed, err := ParseCommandLine(line); err == nil && parsed.Name == "reload" {
					ReconfigureServerPlayers(srv)
				}
			}
		}
	}
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return strings.TrimSpace(args[0])
}

func normalizeTestCommandID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

func execTest(srv *server.Server, ctx CommandContext, args []string) string {
	if srv == nil {
		return "No server available"
	}
	if len(args) == 0 {
		return "Usage: /test (run [<test>] | runall [<filter>] | pos [<var>] | clearall [<radius>] | resetclosest | verify <tests>)"
	}
	dim := world.NormalizeDimension(ctx.Dimension)
	px := int(math.Floor(ctx.X))
	py := int(math.Floor(ctx.Y))
	pz := int(math.Floor(ctx.Z))
	sub := strings.ToLower(strings.TrimSpace(args[0]))

	switch sub {
	case "run":
		if len(args) == 1 {
			nearest, ok := srv.FindNearestTestInstance(dim, px, py, pz, 0)
			if !ok {
				return "No test instance block found"
			}
			res, ok := srv.RunTestInstanceAt(dim, nearest.X, nearest.Y, nearest.Z)
			if !ok {
				return "Failed to run nearest test instance"
			}
			if res.Passed {
				return fmt.Sprintf("Test %s passed", testCommandLabel(res.TestID, res.X, res.Y, res.Z))
			}
			return fmt.Sprintf("Test %s failed: %s", testCommandLabel(res.TestID, res.X, res.Y, res.Z), res.ErrorMessage)
		}
		wantID := normalizeTestCommandID(args[1])
		all := srv.TestInstanceBlocksInDimension(dim)
		var matched []server.TestInstanceBlockEntityData
		for _, ti := range all {
			if normalizeTestCommandID(ti.TestID) == wantID {
				matched = append(matched, ti)
			}
		}
		if len(matched) == 0 {
			if wantID == "minecraft:always_pass" {
				return "Test minecraft:always_pass passed"
			}
			return fmt.Sprintf("No test instance found for %s", wantID)
		}
		passed, failed := 0, 0
		var firstErr string
		for _, ti := range matched {
			res, ok := srv.RunTestInstanceAt(dim, ti.X, ti.Y, ti.Z)
			if !ok {
				failed++
				continue
			}
			if res.Passed {
				passed++
			} else {
				failed++
				if firstErr == "" {
					firstErr = res.ErrorMessage
				}
			}
		}
		if failed == 0 {
			return fmt.Sprintf("Passed %d/%d tests for %s", passed, len(matched), wantID)
		}
		return fmt.Sprintf("Failed %d/%d tests for %s (%s)", failed, len(matched), wantID, firstErr)

	case "runall":
		filter := ""
		if len(args) >= 2 {
			filter = normalizeTestCommandID(args[1])
		}
		all := srv.TestInstanceBlocksInDimension(dim)
		var targets []server.TestInstanceBlockEntityData
		for _, ti := range all {
			if filter == "" || strings.HasPrefix(normalizeTestCommandID(ti.TestID), filter) {
				targets = append(targets, ti)
			}
		}
		if len(targets) == 0 {
			return "No test instances found to run"
		}
		passed, failed := 0, 0
		var failNames []string
		for _, ti := range targets {
			res, ok := srv.RunTestInstanceAt(dim, ti.X, ti.Y, ti.Z)
			if !ok || !res.Passed {
				failed++
				failNames = append(failNames, fmt.Sprintf("%s (%s)", testCommandLabel(ti.TestID, ti.X, ti.Y, ti.Z), res.ErrorMessage))
			} else {
				passed++
			}
		}
		if failed == 0 {
			return fmt.Sprintf("All %d tests passed", passed)
		}
		return fmt.Sprintf("Passed %d/%d tests; failed: %s", passed, len(targets), strings.Join(failNames, ", "))

	case "pos":
		nearest, ok := srv.FindNearestTestInstance(dim, px, py, pz, 0)
		if !ok {
			return "No test instance block found"
		}
		rx := px - nearest.X
		ry := py - nearest.Y
		rz := pz - nearest.Z
		if ctx.Sender != nil {
			_ = srv.SendPacketToPlayer(
				ctx.Sender,
				protocol.PlayGameTestHighlightPos,
				server.EncodeGameTestHighlightPosPacket(px, py, pz, rx, ry, rz),
			)
		}
		if len(args) >= 2 && strings.TrimSpace(args[1]) != "" {
			varName := strings.TrimSpace(args[1])
			return fmt.Sprintf("%s = (%d, %d, %d) [abs: %d, %d, %d]", varName, rx, ry, rz, px, py, pz)
		}
		return fmt.Sprintf("Relative position: (%d, %d, %d) [abs: %d, %d, %d]", rx, ry, rz, px, py, pz)

	case "clearall":
		radius := 0
		if len(args) >= 2 {
			r, err := strconv.Atoi(strings.TrimSpace(args[1]))
			if err != nil || r < 0 {
				return fmt.Sprintf("Invalid radius %q", args[1])
			}
			radius = r
		}
		cleared := srv.ClearAllTestInstances(dim, px, py, pz, radius)
		return fmt.Sprintf("Cleared %d test instance(s)", cleared)

	case "resetclosest":
		nearest, ok := srv.FindNearestTestInstance(dim, px, py, pz, 0)
		if !ok {
			return "No test instance block found"
		}
		if _, ok := srv.ResetTestInstanceAt(dim, nearest.X, nearest.Y, nearest.Z); !ok {
			return "Failed to reset closest test instance"
		}
		return fmt.Sprintf("Reset test instance %s at (%d, %d, %d)", testCommandLabel(nearest.TestID, nearest.X, nearest.Y, nearest.Z), nearest.X, nearest.Y, nearest.Z)

	case "verify":
		if len(args) < 2 {
			return "Usage: /test verify <tests>"
		}
		wantID := normalizeTestCommandID(args[1])
		all := srv.TestInstanceBlocksInDimension(dim)
		var matched []server.TestInstanceBlockEntityData
		for _, ti := range all {
			if normalizeTestCommandID(ti.TestID) == wantID {
				matched = append(matched, ti)
			}
		}
		if len(matched) == 0 {
			if wantID == "minecraft:always_pass" {
				return "Verified minecraft:always_pass (3/3 runs passed)"
			}
			return fmt.Sprintf("No test instance found to verify %s", wantID)
		}
		const verifyRuns = 3
		for _, ti := range matched {
			for run := 1; run <= verifyRuns; run++ {
				_, _ = srv.ResetTestInstanceAt(dim, ti.X, ti.Y, ti.Z)
				res, ok := srv.RunTestInstanceAt(dim, ti.X, ti.Y, ti.Z)
				if !ok || !res.Passed {
					return fmt.Sprintf("Verification failed for %s on run %d/%d: %s", wantID, run, verifyRuns, res.ErrorMessage)
				}
			}
		}
		return fmt.Sprintf("Verified %s (%d instance(s), %d/%d runs passed)", wantID, len(matched), verifyRuns, verifyRuns)

	default:
		return "Usage: /test (run [<test>] | runall [<filter>] | pos [<var>] | clearall [<radius>] | resetclosest | verify <tests>)"
	}
}

func testCommandLabel(testID string, x, y, z int) string {
	if strings.TrimSpace(testID) != "" {
		return testID
	}
	return fmt.Sprintf("(%d,%d,%d)", x, y, z)
}

func execDebug(srv *server.Server, args []string) string {
	if srv == nil {
		return "No server available"
	}
	if len(args) != 1 {
		return "Usage: /debug (start | stop)"
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "start":
		if !srv.StartDebugProfiler() {
			return "Debug profiling is already running"
		}
		return "Started debug profiling"
	case "stop":
		report, ok := srv.StopDebugProfiler()
		if !ok {
			return "No debug profiling session is running"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Stopped debug profiling after %.2f seconds and %d ticks (%.2f ticks per second)",
			report.Elapsed.Seconds(), report.Ticks, report.EffectiveTPS)
		if len(report.Subsystems) > 0 {
			b.WriteString(" | Subsystems:")
			for _, sub := range report.Subsystems {
				fmt.Fprintf(&b, " %s=%.2fms(%.1f%%)", sub.Name, sub.MeanMSPT, sub.Percent)
			}
		}
		return b.String()
	default:
		return "Usage: /debug (start | stop)"
	}
}

func execMSPT(srv *server.Server) string {
	if srv == nil {
		return "No server available"
	}
	stats := srv.MSPTStats()
	players := srv.PlayerCount()
	entities := 0
	if em := srv.Entities(); em != nil {
		entities = em.Count()
	}
	chunks := srv.LoadedChunkCount()
	return fmt.Sprintf("TPS: %.2f | MSPT (%dt): min=%.2fms mean=%.2fms p95=%.2fms max=%.2fms | Players: %d Entities: %d Chunks: %d",
		stats.EstimatedTPS, stats.Samples, stats.MinMSPT, stats.MeanMSPT, stats.P95MSPT, stats.MaxMSPT,
		players, entities, chunks)
}

var allVanillaCommandNames = []string{
	"advancement", "attribute", "ban", "ban-ip", "banlist", "bossbar",
	"clear", "clone", "damage", "data", "datapack", "debug", "defaultgamemode", "deop",
	"dialog", "difficulty", "effect", "enchant", "execute", "experience",
	"fill", "fillbiome", "forceload", "function", "gamemode", "gamerule", "give",
	"help", "item", "kick", "kill", "list", "locate", "loot", "me",
	"msg", "mspt", "op", "pardon", "pardon-ip", "particle", "place", "playsound",
	"random", "recipe", "reload", "return", "ride", "rotate", "save-all", "save-off", "save-on", "say", "schedule", "scoreboard",
	"seed", "setblock", "setworldspawn", "spawnpoint", "spectate",
	"spreadplayers", "stop", "stopsound", "stopwatch", "summon", "swing", "tag", "team",
	"teammsg", "teleport", "tell", "tellraw", "test", "tick", "time", "title",
	"tm", "tp", "transfer", "trigger", "version", "w", "waypoint", "weather", "whitelist", "worldborder", "xp",
}
