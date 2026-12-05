package network

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"regionio/internal/protocol"
	"regionio/internal/server"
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
	ArgParserBool     int32 = 0  // brigadier:bool
	ArgParserFloat    int32 = 1  // brigadier:float
	ArgParserDouble   int32 = 2  // brigadier:double
	ArgParserInteger  int32 = 3  // brigadier:integer
	ArgParserLong     int32 = 4  // brigadier:long
	ArgParserString   int32 = 5  // brigadier:string
	ArgParserEntity   int32 = 6  // minecraft:entity
	ArgParserVec3     int32 = 10 // minecraft:vec3
	ArgParserRotation int32 = 27 // minecraft:rotation
	ArgParserGameMode int32 = 42 // minecraft:gamemode
	ArgParserTime     int32 = 43 // minecraft:time
)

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
	gmTarget := argument("target", ArgParserEntity, []byte{EntityArgSingle | EntityArgPlayersOnly}, true)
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
	msgNode := greedyCmd("msg")
	tellNode := greedyCmd("tell")
	wNode := greedyCmd("w")
	meNode := greedyCmd("me")
	sayNode := greedyCmd("say")
	teammsgNode := greedyCmd("teammsg")
	tmNode := greedyCmd("tm")
	worldborderNode := greedyCmd("worldborder")
	giveNode := greedyCmd("give")
	clearNode := greedyCmd("clear")
	effectNode := greedyCmd("effect")
	enchantNode := greedyCmd("enchant")
	itemNode := greedyCmd("item")
	recipeNode := greedyCmd("recipe")
	advancementNode := greedyCmd("advancement")
	setblockNode := greedyCmd("setblock")
	fillNode := greedyCmd("fill")
	cloneNode := greedyCmd("clone")
	fillbiomeNode := greedyCmd("fillbiome")
	killNode := greedyCmd("kill")
	damageNode := greedyCmd("damage")
	xpNode := greedyCmd("xp")
	experienceNode := greedyCmd("experience")
	summonNode := greedyCmd("summon")
	playsoundNode := greedyCmd("playsound")
	stopsoundNode := greedyCmd("stopsound")
	particleNode := greedyCmd("particle")
	rideNode := greedyCmd("ride")
	spreadplayersNode := greedyCmd("spreadplayers")
	tagNode := greedyCmd("tag")
	attributeNode := greedyCmd("attribute")
	locateNode := greedyCmd("locate")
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
	placeNode := greedyCmd("place")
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
		timeNode,
		weatherNode,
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
		stopwatchNode,
		swingNode,
		listNode,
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
		cmd = signedCmd.Command
	} else {
		var err error
		cmd, err = pkt.Body().String()
		if err != nil {
			return err
		}
	}
	if h.log != nil {
		h.log.Info("command", "player", h.conn.Profile.Name, "cmd", cmd)
	}
	reply := ExecuteCommand(h.srv, h.session, cmd)
	if reply != "" && (h.srv == nil || h.srv.SendCommandFeedback()) {
		return h.srv.SendSystemChat(h.session, reply)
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
		return execDatapack(parsed.Args)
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
		}
	}
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return strings.TrimSpace(args[0])
}

var allVanillaCommandNames = []string{
	"advancement", "attribute", "ban", "ban-ip", "banlist", "bossbar",
	"clear", "clone", "damage", "data", "datapack", "defaultgamemode", "deop",
	"difficulty", "effect", "enchant", "execute", "experience",
	"fill", "fillbiome", "forceload", "function", "gamemode", "gamerule", "give",
	"help", "item", "kick", "kill", "list", "locate", "loot", "me",
	"msg", "op", "pardon", "pardon-ip", "particle", "place", "playsound",
	"random", "recipe", "reload", "return", "ride", "rotate", "save-all", "save-off", "save-on", "say", "schedule", "scoreboard",
	"seed", "setblock", "setworldspawn", "spawnpoint", "spectate",
	"spreadplayers", "stop", "stopsound", "stopwatch", "summon", "swing", "tag", "team",
	"teammsg", "teleport", "tell", "tellraw", "tick", "time", "title",
	"tm", "tp", "transfer", "trigger", "version", "w", "weather", "whitelist", "worldborder", "xp",
}
