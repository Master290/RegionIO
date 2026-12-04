package server

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"regionio/internal/world"
)

// MaxGiveItemCountMultiplier is the vanilla multiplier (100 stacks) for /give.
const MaxGiveItemCountMultiplier int32 = 100

// ParsedItemSpec holds a parsed item argument from /give, /clear, or /item
// (e.g. `minecraft:diamond_sword[damage=10,custom_name="Excalibur",enchantments={"minecraft:sharpness":5}]`).
type ParsedItemSpec struct {
	ItemID        string
	NumericID     int32
	Meta          ItemMeta
	Trim          ArmorTrim
	PotionType    string
	MapID         int32
	HasMapID      bool
	WritableBook  *WritableBookContent
	WrittenBook   *WrittenBookContent
	HasDamageSpec bool
	HasNameSpec   bool
	HasEnchSpec   bool
	HasPotionSpec bool
	HasTrimSpec   bool
}

// ParseItemArgument parses an item argument token (with optional `[k=v,...]`
// data component bracket syntax) into a ParsedItemSpec.
func ParseItemArgument(raw string) (ParsedItemSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedItemSpec{}, fmt.Errorf("empty item identifier")
	}

	// Ensure the default recipe book is initialized so all item IDs are registered.
	_ = DefaultRecipeBook()

	baseID := s
	var compPart string
	if openIdx := strings.IndexByte(s, '['); openIdx >= 0 {
		if !strings.HasSuffix(s, "]") {
			return ParsedItemSpec{}, fmt.Errorf("malformed item component bracket in %q", raw)
		}
		baseID = strings.TrimSpace(s[:openIdx])
		compPart = strings.TrimSpace(s[openIdx+1 : len(s)-1])
	}
	if idx := strings.IndexByte(baseID, '{'); idx >= 0 {
		baseID = strings.TrimSpace(baseID[:idx])
	}

	canonID := canonicalItemName(baseID)
	numID, ok := world.ItemNameToID(canonID)
	if !ok || numID <= 0 {
		return ParsedItemSpec{}, fmt.Errorf("unknown item %q", baseID)
	}

	spec := ParsedItemSpec{
		ItemID:    canonID,
		NumericID: numID,
	}

	if compPart != "" {
		if err := parseItemComponentsBracket(&spec, compPart); err != nil {
			return ParsedItemSpec{}, err
		}
	}
	return spec, nil
}

func canonicalItemName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return ""
	}
	if !strings.Contains(name, ":") {
		return "minecraft:" + name
	}
	return name
}

func parseItemComponentsBracket(spec *ParsedItemSpec, compPart string) error {
	entries := splitTopLevelCSV(compPart)
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			return fmt.Errorf("invalid component assignment %q", entry)
		}
		key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry[:eq])), "minecraft:")
		val := strings.TrimSpace(entry[eq+1:])

		switch key {
		case "damage":
			dmg, err := strconv.ParseInt(val, 10, 32)
			if err != nil || dmg < 0 {
				return fmt.Errorf("invalid damage component %q", val)
			}
			spec.Meta.Damage = int32(dmg)
			spec.HasDamageSpec = true

		case "repair_cost":
			rc, err := strconv.ParseInt(val, 10, 32)
			if err != nil || rc < 0 {
				return fmt.Errorf("invalid repair_cost component %q", val)
			}
			spec.Meta.RepairCost = int32(rc)

		case "custom_name", "item_name":
			unquoted := trimMatchingQuotes(val)
			if comp, err := ParseChatComponentJSON(unquoted); err == nil && !comp.IsEmpty() {
				spec.Meta.CustomName = comp.PlainText()
			} else {
				spec.Meta.CustomName = unquoted
			}
			spec.HasNameSpec = true

		case "potion_contents", "potion":
			pVal := trimMatchingQuotes(val)
			if strings.HasPrefix(pVal, "{") && strings.HasSuffix(pVal, "}") {
				var obj map[string]any
				if err := json.Unmarshal([]byte(pVal), &obj); err == nil {
					if pStr, ok := obj["potion"].(string); ok {
						pVal = pStr
					}
				}
			}
			pCanon := canonicalItemName(pVal)
			if _, ok := PotionByID(pCanon); !ok {
				return fmt.Errorf("unknown potion %q", pVal)
			}
			spec.PotionType = pCanon
			spec.HasPotionSpec = true

		case "map_id":
			mid, err := strconv.ParseInt(val, 10, 32)
			if err != nil {
				return fmt.Errorf("invalid map_id %q", val)
			}
			spec.MapID = int32(mid)
			spec.HasMapID = true

		case "enchantments", "stored_enchantments":
			if err := parseEnchantmentsComponentValue(&spec.Meta, val); err != nil {
				return err
			}
			spec.HasEnchSpec = true

		case "trim":
			trim, err := parseArmorTrimComponentValue(val)
			if err != nil {
				return err
			}
			spec.Trim = trim
			spec.HasTrimSpec = true

		case "can_place_on":
			entries, err := parseAdventurePredicateComponentValue(val)
			if err != nil {
				return err
			}
			spec.Meta.CanPlaceOn = entries

		case "can_break":
			entries, err := parseAdventurePredicateComponentValue(val)
			if err != nil {
				return err
			}
			spec.Meta.CanBreak = entries
		}
	}
	return nil
}

func parseAdventurePredicateComponentValue(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty adventure predicate")
	}
	var rawEntries []string
	var extractPredicateNode func(node string)
	extractPredicateNode = func(node string) {
		node = strings.TrimSpace(node)
		if node == "" {
			return
		}
		if strings.HasPrefix(node, "[") && strings.HasSuffix(node, "]") {
			inner := strings.TrimSpace(node[1 : len(node)-1])
			for _, tok := range splitTopLevelCSV(inner) {
				extractPredicateNode(tok)
			}
			return
		}
		if strings.HasPrefix(node, "{") && strings.HasSuffix(node, "}") {
			var obj map[string]any
			if err := json.Unmarshal([]byte(node), &obj); err == nil {
				if preds, ok := obj["predicates"].([]any); ok {
					for _, p := range preds {
						if pm, ok := p.(map[string]any); ok {
							rawEntries = appendAdventureBlocksValue(rawEntries, pm["blocks"])
						}
					}
				} else {
					rawEntries = appendAdventureBlocksValue(rawEntries, obj["blocks"])
				}
				return
			}
			// Fallback SNBT key:value compound parser (unquoted keys such as `{predicates:[{blocks:"stone"}]}`).
			inner := strings.TrimSpace(node[1 : len(node)-1])
			for _, pair := range splitTopLevelCSV(inner) {
				pair = strings.TrimSpace(pair)
				sep := strings.IndexAny(pair, ":=")
				if sep <= 0 {
					continue
				}
				k := strings.ToLower(trimMatchingQuotes(strings.TrimSpace(pair[:sep])))
				v := strings.TrimSpace(pair[sep+1:])
				switch k {
				case "predicates", "blocks":
					extractPredicateNode(v)
				}
			}
			return
		}
		rawEntries = append(rawEntries, trimMatchingQuotes(node))
	}
	extractPredicateNode(s)
	norm := NormalizeAdventureBlockEntries(rawEntries)
	if len(norm) == 0 {
		return nil, fmt.Errorf("invalid adventure predicate %q", raw)
	}
	return norm, nil
}

func appendAdventureBlocksValue(dst []string, val any) []string {
	switch v := val.(type) {
	case string:
		return append(dst, v)
	case []any:
		for _, elem := range v {
			if s, ok := elem.(string); ok {
				dst = append(dst, s)
			}
		}
	}
	return dst
}

func parseArmorTrimComponentValue(raw string) (ArmorTrim, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return ArmorTrim{}, fmt.Errorf("invalid trim component %q", raw)
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(s), &obj); err == nil {
		trim := ArmorTrim{
			Material: canonicalItemName(obj["material"]),
			Pattern:  canonicalItemName(obj["pattern"]),
		}
		if !trim.IsValid() {
			return ArmorTrim{}, fmt.Errorf("invalid trim material/pattern in %q", raw)
		}
		return trim, nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	var mat, pat string
	for _, pair := range splitTopLevelCSV(inner) {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		sep := strings.IndexAny(pair, ":=")
		if sep <= 0 {
			return ArmorTrim{}, fmt.Errorf("invalid trim entry %q", pair)
		}
		k := strings.ToLower(trimMatchingQuotes(strings.TrimSpace(pair[:sep])))
		v := trimMatchingQuotes(strings.TrimSpace(pair[sep+1:]))
		switch k {
		case "material":
			mat = canonicalItemName(v)
		case "pattern":
			pat = canonicalItemName(v)
		}
	}
	trim := ArmorTrim{Material: mat, Pattern: pat}
	if !trim.IsValid() {
		return ArmorTrim{}, fmt.Errorf("invalid trim material/pattern in %q", raw)
	}
	return trim, nil
}

func parseEnchantmentsComponentValue(meta *ItemMeta, raw string) error {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var rawMap map[string]any
		if err := json.Unmarshal([]byte(s), &rawMap); err == nil {
			if levelsObj, ok := rawMap["levels"].(map[string]any); ok {
				rawMap = levelsObj
			}
			for k, v := range rawMap {
				def, ok := EnchantmentByID(k)
				if !ok {
					return fmt.Errorf("unknown enchantment %q", k)
				}
				lvlFloat, ok := v.(float64)
				if !ok || int(lvlFloat) < 1 {
					return fmt.Errorf("invalid level for enchantment %q", k)
				}
				meta.SetEnchantment(def.ID, int(lvlFloat))
			}
			return nil
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		for _, pair := range splitTopLevelCSV(inner) {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			sep := strings.IndexAny(pair, ":=")
			if sep <= 0 {
				return fmt.Errorf("invalid enchantment entry %q", pair)
			}
			// Handle "minecraft:sharpness:5" where the last colon separates the level.
			lastColon := strings.LastIndexByte(pair, ':')
			if eqIdx := strings.IndexByte(pair, '='); eqIdx > 0 {
				sep = eqIdx
			} else if lastColon > 0 {
				sep = lastColon
			}
			enchKey := trimMatchingQuotes(strings.TrimSpace(pair[:sep]))
			lvlStr := strings.TrimSpace(pair[sep+1:])
			def, ok := EnchantmentByID(enchKey)
			if !ok {
				return fmt.Errorf("unknown enchantment %q", enchKey)
			}
			lvl, err := strconv.Atoi(lvlStr)
			if err != nil || lvl < 1 {
				return fmt.Errorf("invalid enchantment level %q", lvlStr)
			}
			meta.SetEnchantment(def.ID, lvl)
		}
		return nil
	}
	return fmt.Errorf("invalid enchantments component %q", raw)
}

func splitTopLevelCSV(s string) []string {
	var out []string
	depth := 0
	inQuotes := false
	var quoteChar byte
	start := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuotes {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == quoteChar {
				inQuotes = false
			}
			continue
		}
		switch ch {
		case '"', '\'':
			inQuotes = true
			quoteChar = ch
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func trimMatchingQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

// MaxStackSizeForSpec returns the maximum stack size (1, 16, or 64) for an item spec.
func MaxStackSizeForSpec(spec ParsedItemSpec) int32 {
	if MaxItemDurability(spec.ItemID) > 0 || spec.Meta.Damage > 0 || spec.Meta.CustomName != "" ||
		len(spec.Meta.Enchantments) > 0 || len(spec.Meta.StoredEnchantments) > 0 || spec.Meta.RepairCost > 0 {
		return 1
	}
	name := strings.TrimPrefix(spec.ItemID, "minecraft:")
	switch name {
	case "writable_book", "enchanted_book", "potion", "splash_potion", "lingering_potion",
		"milk_bucket", "water_bucket", "lava_bucket", "powder_snow_bucket",
		"axolotl_bucket", "cod_bucket", "salmon_bucket", "tropical_fish_bucket", "pufferfish_bucket", "tadpole_bucket",
		"mushroom_stew", "rabbit_stew", "beetroot_soup", "suspicious_stew",
		"saddle", "minecart", "chest_minecart", "furnace_minecart", "tnt_minecart", "hopper_minecart",
		"totem_of_undying", "spyglass", "goat_horn", "Recovery_compass":
		return 1
	case "written_book", "ender_pearl", "snowball", "egg", "honey_bottle", "bucket", "armor_stand":
		return 16
	}
	if strings.HasSuffix(name, "_boat") || strings.HasSuffix(name, "_raft") ||
		strings.HasSuffix(name, "_horse_armor") || strings.HasPrefix(name, "music_disc_") ||
		strings.HasSuffix(name, "_banner_pattern") || strings.HasSuffix(name, "_shulker_box") || name == "shulker_box" {
		return 1
	}
	if strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_hanging_sign") || strings.HasSuffix(name, "_banner") {
		return 16
	}
	return MaxItemStackSize
}

// HandleItemAndStatusCommand dispatches /give, /clear, /effect, /enchant, and
// /item, returning handled=true when cmdName matches one of those commands.
func (s *Server) HandleItemAndStatusCommand(sender *PlayerSession, cmdName string, args []string) (reply string, handled bool) {
	switch strings.ToLower(strings.TrimSpace(cmdName)) {
	case "give":
		return s.HandleGiveCommand(sender, args), true
	case "clear":
		return s.HandleClearCommand(sender, args), true
	case "effect":
		return s.HandleEffectCommand(sender, args), true
	case "enchant":
		return s.HandleEnchantCommand(sender, args), true
	case "item":
		return s.HandleItemCommand(sender, args), true
	default:
		return "", false
	}
}

// AllKnownItemNames returns a sorted slice of all registered canonical item IDs.
func AllKnownItemNames() []string {
	_ = DefaultRecipeBook()
	var names []string
	seen := make(map[string]bool, 1500)
	for id := int32(1); id <= 1600; id++ {
		name := world.ItemIDToName(id)
		if name == "" || name == "minecraft:air" || strings.HasPrefix(name, "minecraft:item_") || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}
