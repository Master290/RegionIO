package network

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"regionio/internal/protocol"
	"regionio/internal/server"
)

const maxCommandSuggestionLen = 32500 // Vanilla ServerboundCommandSuggestionPacket max command length

// EncodeCommandSuggestionSBPacket encodes ServerboundCommandSuggestionPacket (0x0f):
// VarInt(id), String(command).
func EncodeCommandSuggestionSBPacket(id int32, command string) []byte {
	w := protocol.NewWriter(8 + len(command))
	w.VarInt(id)
	w.String(command)
	return w.Bytes()
}

// DecodeCommandSuggestionSBPacket decodes ServerboundCommandSuggestionPacket (0x0f).
func DecodeCommandSuggestionSBPacket(r *protocol.Reader) (id int32, command string, err error) {
	id, err = r.VarInt()
	if err != nil {
		return 0, "", err
	}
	command, err = r.String()
	if err != nil {
		return 0, "", err
	}
	if utf8.RuneCountInString(command) > maxCommandSuggestionLen {
		return 0, "", fmt.Errorf("command_suggestion: command exceeds max length %d", maxCommandSuggestionLen)
	}
	if r.Remaining() != 0 {
		return 0, "", fmt.Errorf("command_suggestion: %d trailing bytes", r.Remaining())
	}
	return id, command, nil
}

// EncodeCommandSuggestionsPacket encodes ClientboundCommandSuggestionsPacket (0x0f):
// VarInt(id), VarInt(start), VarInt(length), VarInt(count), followed by (String text, Bool hasTooltip=false).
func EncodeCommandSuggestionsPacket(id, start, length int32, suggestions []string) []byte {
	w := protocol.NewWriter(16 + len(suggestions)*16)
	w.VarInt(id)
	w.VarInt(start)
	w.VarInt(length)
	w.VarInt(int32(len(suggestions)))
	for _, s := range suggestions {
		w.String(s)
		w.Bool(false) // no tooltip
	}
	return w.Bytes()
}

// DecodeCommandSuggestionsPacket decodes ClientboundCommandSuggestionsPacket (0x0f).
func DecodeCommandSuggestionsPacket(r *protocol.Reader) (id, start, length int32, suggestions []string, err error) {
	id, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, nil, err
	}
	start, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, nil, err
	}
	length, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, nil, err
	}
	count, err := r.VarInt()
	if err != nil {
		return 0, 0, 0, nil, err
	}
	if count < 0 || count > 4096 || int(count) > r.Remaining()/2 {
		return 0, 0, 0, nil, fmt.Errorf("command_suggestions: invalid count %d", count)
	}
	suggestions = make([]string, 0, count)
	for i := int32(0); i < count; i++ {
		text, err := r.String()
		if err != nil {
			return 0, 0, 0, nil, err
		}
		hasTooltip, err := r.Bool()
		if err != nil {
			return 0, 0, 0, nil, err
		}
		if hasTooltip {
			return 0, 0, 0, nil, errors.New("command_suggestions: unexpected tooltip tag")
		}
		suggestions = append(suggestions, text)
	}
	return id, start, length, suggestions, nil
}

// ComputeCommandSuggestions computes Brigadier tab-completion candidates for an
// input command buffer (e.g. "/gamem", "/gamemode c", "/gamerule keep", "/tp A").
func ComputeCommandSuggestions(srv *server.Server, sender *server.PlayerSession, input string) (start, length int32, suggestions []string) {
	if len(input) > maxCommandSuggestionLen {
		end := maxCommandSuggestionLen
		for end > 0 && !utf8.RuneStart(input[end]) {
			end--
		}
		input = input[:end]
	}
	hasSlash := strings.HasPrefix(input, "/")
	raw := input
	baseOffset := int32(0)
	if hasSlash {
		raw = input[1:]
		baseOffset = 1
	}

	// Find last whitespace boundary to determine which token is being completed.
	lastSpace := strings.LastIndexByte(raw, ' ')
	if lastSpace < 0 {
		// Completing the command name itself.
		prefix := strings.ToLower(raw)
		start = baseOffset
		length = int32(len(raw))
		for _, cmd := range allVanillaCommandNames {
			if strings.HasPrefix(cmd, prefix) {
				suggestions = append(suggestions, cmd)
			}
		}
		return start, length, suggestions
	}

	cmdPart := strings.TrimSpace(raw[:lastSpace])
	tokenPrefix := raw[lastSpace+1:]
	start = baseOffset + int32(lastSpace+1)
	length = int32(len(tokenPrefix))
	lowerPrefix := strings.ToLower(tokenPrefix)

	fields := strings.Fields(cmdPart)
	if len(fields) == 0 {
		return start, length, nil
	}
	cmdName := strings.ToLower(fields[0])
	argIdx := len(fields) // 1 = first argument after command name

	var candidates []string
	onlinePlayers := func() []string {
		var out []string
		if srv != nil {
			for _, snap := range srv.PlayerSnapshots() {
				if snap.Profile.Name != "" {
					out = append(out, snap.Profile.Name)
				}
			}
		}
		sort.Strings(out)
		return append([]string{"@a", "@e", "@p", "@r", "@s"}, out...)
	}

	switch cmdName {
	case "gamemode", "defaultgamemode":
		if argIdx == 1 {
			candidates = []string{"adventure", "creative", "spectator", "survival"}
		} else if argIdx == 2 && cmdName == "gamemode" {
			candidates = onlinePlayers()
		}
	case "difficulty":
		if argIdx == 1 {
			candidates = []string{"easy", "hard", "normal", "peaceful"}
		}
	case "weather":
		if argIdx == 1 {
			candidates = []string{"clear", "rain", "thunder"}
		}
	case "time":
		if argIdx == 1 {
			candidates = []string{"add", "query", "set"}
		} else if argIdx == 2 {
			switch strings.ToLower(fields[1]) {
			case "set":
				candidates = []string{"day", "midnight", "night", "noon"}
			case "query":
				candidates = []string{"day", "daytime", "gametime"}
			}
		}
	case "gamerule":
		if argIdx == 1 {
			candidates = server.AllGameRuleNames()
		} else if argIdx == 2 {
			if def, ok := server.LookupGameRule(fields[1]); ok && def.Type == server.GameRuleTypeBool {
				candidates = []string{"false", "true"}
			}
		}
	case "whitelist":
		if argIdx == 1 {
			candidates = []string{"add", "list", "off", "on", "reload", "remove"}
		} else if argIdx == 2 && (fields[1] == "add" || fields[1] == "remove") {
			candidates = onlinePlayers()
		}
	case "tp", "teleport", "kill", "op", "deop", "kick", "ban", "spawnpoint", "spectate", "msg", "tell", "w":
		if argIdx == 1 {
			candidates = onlinePlayers()
		} else if argIdx == 2 && (cmdName == "tp" || cmdName == "teleport") {
			candidates = onlinePlayers()
		}
	case "give", "clear":
		if argIdx == 1 {
			candidates = onlinePlayers()
		} else if argIdx == 2 {
			candidates = server.AllKnownItemNames()
		}
	case "enchant":
		if argIdx == 1 {
			candidates = onlinePlayers()
		} else if argIdx == 2 {
			defs := server.DefaultEnchantmentRegistry().All()
			candidates = make([]string, 0, len(defs))
			for _, d := range defs {
				candidates = append(candidates, d.ID)
			}
		}
	case "effect":
		if argIdx == 1 {
			candidates = []string{"clear", "give"}
		} else if argIdx == 2 {
			candidates = onlinePlayers()
		} else if argIdx == 3 {
			candidates = []string{
				"minecraft:absorption", "minecraft:bad_omen", "minecraft:blindness",
				"minecraft:conduit_power", "minecraft:darkness", "minecraft:dolphins_grace",
				"minecraft:fire_resistance", "minecraft:glowing", "minecraft:haste",
				"minecraft:health_boost", "minecraft:hero_of_the_village", "minecraft:hunger",
				"minecraft:infested", "minecraft:instant_damage", "minecraft:instant_health",
				"minecraft:invisibility", "minecraft:jump_boost", "minecraft:levitation",
				"minecraft:luck", "minecraft:mining_fatigue", "minecraft:nausea",
				"minecraft:night_vision", "minecraft:oozing", "minecraft:poison",
				"minecraft:raid_omen", "minecraft:regeneration", "minecraft:resistance",
				"minecraft:saturation", "minecraft:slow_falling", "minecraft:slowness",
				"minecraft:speed", "minecraft:strength", "minecraft:trial_omen",
				"minecraft:unluck", "minecraft:water_breathing", "minecraft:weakness",
				"minecraft:weaving", "minecraft:wind_charged", "minecraft:wither",
			}
		} else if argIdx == 4 && strings.EqualFold(fields[1], "give") {
			candidates = []string{"infinite"}
		}
	case "xp", "experience":
		if argIdx == 1 {
			candidates = []string{"add", "query", "set"}
		} else if argIdx == 2 {
			candidates = onlinePlayers()
		} else if argIdx == 3 && strings.EqualFold(fields[1], "query") {
			candidates = []string{"levels", "points"}
		} else if argIdx == 4 && (strings.EqualFold(fields[1], "add") || strings.EqualFold(fields[1], "set")) {
			candidates = []string{"levels", "points"}
		}
	case "recipe":
		if argIdx == 1 {
			candidates = []string{"give", "take"}
		} else if argIdx == 2 {
			candidates = onlinePlayers()
		} else if argIdx == 3 {
			candidates = []string{"*"}
		}
	case "help":
		if argIdx == 1 {
			candidates = allVanillaCommandNames
		}
	case "save-all":
		if argIdx == 1 {
			candidates = []string{"flush"}
		}
	case "list":
		if argIdx == 1 {
			candidates = []string{"uuids"}
		}
	case "tick":
		if argIdx == 1 {
			candidates = []string{"freeze", "query", "rate", "sprint", "step", "unfreeze"}
		}
	case "forceload":
		if argIdx == 1 {
			candidates = []string{"add", "query", "remove"}
		}
	case "locate":
		if argIdx == 1 {
			candidates = []string{"biome", "poi", "structure"}
		}
	case "data":
		if argIdx == 1 {
			candidates = []string{"get", "merge", "modify", "remove"}
		} else if argIdx == 2 {
			candidates = []string{"block", "entity", "storage"}
		}
	case "place":
		if argIdx == 1 {
			candidates = []string{"feature", "jigsaw", "structure", "template"}
		}
	case "random":
		if argIdx == 1 {
			candidates = []string{"reset", "roll", "value"}
		}
	case "loot":
		if argIdx == 1 {
			candidates = []string{"give", "insert", "replace", "spawn"}
		}
	case "return":
		if argIdx == 1 {
			candidates = []string{"fail", "run"}
		}
	case "rotate":
		if argIdx == 1 {
			candidates = onlinePlayers()
		}
	case "function":
		if argIdx == 1 && srv != nil {
			candidates = srv.FunctionNames()
		} else if argIdx == 2 {
			candidates = []string{"with"}
		} else if argIdx == 3 && strings.EqualFold(fields[2], "with") {
			candidates = []string{"block", "entity", "storage"}
		}
	case "schedule":
		if argIdx == 1 {
			candidates = []string{"clear", "function"}
		} else if argIdx == 2 && srv != nil {
			candidates = srv.FunctionNames()
		} else if argIdx == 4 && strings.EqualFold(fields[1], "function") {
			candidates = []string{"append", "replace"}
		}
	case "summon":
		if argIdx == 1 {
			candidates = []string{
				"minecraft:allay", "minecraft:armadillo", "minecraft:armor_stand", "minecraft:axolotl",
				"minecraft:bat", "minecraft:bee", "minecraft:blaze", "minecraft:boat", "minecraft:bogged",
				"minecraft:breeze", "minecraft:camel", "minecraft:cat", "minecraft:cave_spider",
				"minecraft:chest_minecart", "minecraft:chicken", "minecraft:cod", "minecraft:copper_golem",
				"minecraft:cow", "minecraft:creaking", "minecraft:creeper", "minecraft:dolphin",
				"minecraft:donkey", "minecraft:drowned", "minecraft:elder_guardian", "minecraft:end_crystal",
				"minecraft:ender_dragon", "minecraft:enderman", "minecraft:endermite", "minecraft:evoker",
				"minecraft:experience_orb", "minecraft:firework_rocket", "minecraft:fox", "minecraft:frog",
				"minecraft:ghast", "minecraft:glow_squid", "minecraft:goat", "minecraft:guardian",
				"minecraft:hoglin", "minecraft:horse", "minecraft:husk", "minecraft:iron_golem",
				"minecraft:item", "minecraft:item_frame", "minecraft:lightning_bolt", "minecraft:llama",
				"minecraft:magma_cube", "minecraft:minecart", "minecraft:mooshroom", "minecraft:mule",
				"minecraft:nautilus", "minecraft:ocelot", "minecraft:painting", "minecraft:panda",
				"minecraft:parrot", "minecraft:phantom", "minecraft:pig", "minecraft:piglin",
				"minecraft:piglin_brute", "minecraft:pillager", "minecraft:polar_bear", "minecraft:pufferfish",
				"minecraft:rabbit", "minecraft:ravager", "minecraft:salmon", "minecraft:sheep",
				"minecraft:shulker", "minecraft:silverfish", "minecraft:skeleton", "minecraft:skeleton_horse",
				"minecraft:slime", "minecraft:sniffer", "minecraft:snow_golem", "minecraft:spider",
				"minecraft:squid", "minecraft:stray", "minecraft:strider", "minecraft:tadpole",
				"minecraft:tnt", "minecraft:trader_llama", "minecraft:trident", "minecraft:tropical_fish",
				"minecraft:turtle", "minecraft:vex", "minecraft:villager", "minecraft:vindicator",
				"minecraft:wandering_trader", "minecraft:warden", "minecraft:witch", "minecraft:wither",
				"minecraft:wither_skeleton", "minecraft:wolf", "minecraft:zoglin", "minecraft:zombie",
				"minecraft:zombie_horse", "minecraft:zombie_nautilus", "minecraft:zombie_villager",
				"minecraft:zombified_piglin",
			}
		} else if argIdx >= 2 && argIdx <= 4 {
			candidates = []string{"~"}
		}
	case "fill":
		if argIdx >= 1 && argIdx <= 6 {
			candidates = []string{"~"}
		} else if argIdx == 7 {
			candidates = server.AllKnownItemNames()
		} else if argIdx == 8 {
			candidates = []string{"destroy", "hollow", "keep", "outline", "replace"}
		}
	case "clone":
		if argIdx >= 1 && argIdx <= 9 {
			candidates = []string{"~"}
		} else if argIdx == 10 {
			candidates = []string{"filtered", "masked", "replace"}
		} else if argIdx == 11 {
			candidates = []string{"force", "move", "normal"}
		}
	case "attribute":
		if argIdx == 1 {
			candidates = onlinePlayers()
		} else if argIdx == 2 {
			candidates = []string{
				"minecraft:armor", "minecraft:armor_toughness", "minecraft:attack_damage",
				"minecraft:attack_speed", "minecraft:block_interaction_range",
				"minecraft:entity_interaction_range", "minecraft:fall_damage_multiplier",
				"minecraft:gravity", "minecraft:jump_strength", "minecraft:knockback_resistance",
				"minecraft:luck", "minecraft:max_health", "minecraft:movement_speed",
				"minecraft:safe_fall_distance", "minecraft:scale", "minecraft:step_height",
			}
		} else if argIdx == 3 {
			candidates = []string{"base", "get", "modifier"}
		} else if argIdx == 4 {
			switch strings.ToLower(fields[3]) {
			case "base":
				candidates = []string{"get", "reset", "set"}
			case "modifier":
				candidates = []string{"add", "remove", "value"}
			}
		} else if argIdx == 7 && len(fields) > 4 && strings.EqualFold(fields[3], "modifier") && strings.EqualFold(fields[4], "add") {
			candidates = []string{"add_multiplied_base", "add_multiplied_total", "add_value"}
		}
	case "advancement":
		if argIdx == 1 {
			candidates = []string{"grant", "revoke"}
		} else if argIdx == 2 {
			candidates = onlinePlayers()
		} else if argIdx == 3 {
			candidates = []string{"everything", "from", "only", "through", "until"}
		}
	}

	for _, c := range candidates {
		if strings.HasPrefix(strings.ToLower(c), lowerPrefix) {
			suggestions = append(suggestions, c)
		}
	}
	return start, length, suggestions
}

func (h *handler) handleCommandSuggestion(pkt protocol.Packet) error {
	if err := h.checkHeavyOpRateLimit(heavyOpCommandSuggestion, time.Now()); err != nil {
		return err
	}
	id, cmd, err := DecodeCommandSuggestionSBPacket(pkt.Body())
	if err != nil {
		return err
	}
	start, length, suggestions := ComputeCommandSuggestions(h.srv, h.session, cmd)
	return h.conn.Send(protocol.PlayCommandSuggestions, EncodeCommandSuggestionsPacket(id, start, length, suggestions))
}
