package server

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"regionio/internal/world"
)

// --- 5. /item (replace | modify) (block | entity) ---

// ResolvePlayerInventorySlot resolves a vanilla slot identifier
// (e.g. "weapon", "weapon.mainhand", "weapon.offhand", "armor.head",
// "armor.chest", "armor.legs", "armor.feet", "hotbar.0".."hotbar.8",
// "inventory.0".."inventory.26", "container.0".."container.45") to a
// PlayerSession 46-slot container index.
func ResolvePlayerInventorySlot(session *PlayerSession, slotName string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(slotName))
	switch s {
	case "weapon", "weapon.mainhand":
		sel := 0
		if session != nil {
			sel = int(session.SelectedSlot())
			if sel < 0 || sel >= world.HotbarSlotCount {
				sel = 0
			}
		}
		return world.HotbarContainerOffset + sel, nil
	case "weapon.offhand":
		return 45, nil
	case "armor.head":
		return ArmorSlotHead, nil
	case "armor.chest":
		return ArmorSlotChest, nil
	case "armor.legs":
		return ArmorSlotLegs, nil
	case "armor.feet":
		return ArmorSlotFeet, nil
	}

	if strings.HasPrefix(s, "hotbar.") {
		idx, err := strconv.Atoi(strings.TrimPrefix(s, "hotbar."))
		if err != nil || idx < 0 || idx >= world.HotbarSlotCount {
			return -1, fmt.Errorf("invalid hotbar slot %q (expected hotbar.0..hotbar.8)", slotName)
		}
		return world.HotbarContainerOffset + idx, nil
	}
	if strings.HasPrefix(s, "inventory.") {
		idx, err := strconv.Atoi(strings.TrimPrefix(s, "inventory."))
		if err != nil || idx < 0 || idx >= 27 {
			return -1, fmt.Errorf("invalid inventory slot %q (expected inventory.0..inventory.26)", slotName)
		}
		return 9 + idx, nil
	}
	if strings.HasPrefix(s, "container.") {
		idx, err := strconv.Atoi(strings.TrimPrefix(s, "container."))
		if err != nil || idx < 0 || idx >= world.PlayerInventorySlots {
			return -1, fmt.Errorf("invalid player container slot %q", slotName)
		}
		if idx < 9 {
			return world.HotbarContainerOffset + idx, nil
		}
		return idx, nil
	}
	return -1, fmt.Errorf("unknown entity slot %q", slotName)
}

// ParseBlockContainerSlot parses a block container slot name ("container.0".."container.26").
func ParseBlockContainerSlot(slotName string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(slotName))
	if !strings.HasPrefix(s, "container.") {
		return -1, fmt.Errorf("invalid block slot %q (expected container.<index>)", slotName)
	}
	idx, err := strconv.Atoi(strings.TrimPrefix(s, "container."))
	if err != nil || idx < 0 || idx >= ChestSlotCount {
		return -1, fmt.Errorf("block container slot %q out of range", slotName)
	}
	return idx, nil
}

func parseCommandBlockCoord(raw string, origin int) (int, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "~") {
		rest := strings.TrimSpace(s[1:])
		if rest == "" {
			return origin, nil
		}
		off, err := strconv.ParseFloat(rest, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid relative coordinate %q", raw)
		}
		return origin + int(math.Floor(off)), nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid block coordinate %q", raw)
	}
	return v, nil
}

func parseCommandBlockPos(sender *PlayerSession, args []string) (x, y, z int, err error) {
	if len(args) < 3 {
		return 0, 0, 0, fmt.Errorf("missing block coordinates <x> <y> <z>")
	}
	var ox, oy, oz int
	if sender != nil {
		snap := sender.Snapshot()
		ox = int(math.Floor(snap.X))
		oy = int(math.Floor(snap.Y))
		oz = int(math.Floor(snap.Z))
	}
	x, err = parseCommandBlockCoord(args[0], ox)
	if err != nil {
		return 0, 0, 0, err
	}
	y, err = parseCommandBlockCoord(args[1], oy)
	if err != nil {
		return 0, 0, 0, err
	}
	z, err = parseCommandBlockCoord(args[2], oz)
	if err != nil {
		return 0, 0, 0, err
	}
	return x, y, z, nil
}

// GetBlockContainerSlotItem reads an item and its spec from a block container
// (chest, furnace/blast_furnace/smoker, brewing stand, or lectern) at (x, y, z).
func (s *Server) GetBlockContainerSlotItem(dim string, x, y, z, slot int) (world.ItemStack, ParsedItemSpec, error) {
	if s == nil {
		return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("server unavailable")
	}
	dim = world.NormalizeDimension(dim)
	var state uint16
	if cache := s.chunksForDimension(dim); cache != nil {
		state = cache.GetBlock(x, y, z)
	}

	switch {
	case IsChestBlock(state):
		if slot < 0 || slot >= ChestSlotCount {
			return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("chest slot %d out of range [0..26]", slot)
		}
		st := s.ChestSlots(x, y, z)[slot]
		return st, specFromStack(st), nil

	case IsFurnaceBlock(state):
		if slot < 0 || slot >= FurnaceSlotCount {
			return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("furnace slot %d out of range [0..2]", slot)
		}
		st := s.FurnaceSlots(x, y, z)[slot]
		return st, specFromStack(st), nil

	case IsBrewingStandBlock(state):
		if slot < 0 || slot >= BrewingStandSlotCount {
			return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("brewing stand slot %d out of range [0..4]", slot)
		}
		st := s.BrewingStandSlots(x, y, z)[slot]
		spec := specFromStack(st)
		if slot < 3 {
			spec.PotionType = s.GetBrewingSlotPotionType(x, y, z, slot)
		}
		return st, spec, nil

	case IsLecternBlock(state):
		if slot != 0 {
			return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("lectern only supports container.0")
		}
		lec, ok := s.GetLecternAt(dim, x, y, z)
		if !ok || lec == nil || !lec.HasBook() {
			return world.ItemStack{}, ParsedItemSpec{}, nil
		}
		spec := specFromStack(lec.Book)
		spec.WritableBook = lec.Writable
		spec.WrittenBook = lec.Written
		return lec.Book, spec, nil

	default:
		// Fallback if a chest or furnace state was populated directly in tests without placing the block state.
		if f, ok := s.FurnaceAt(x, y, z); ok && slot >= 0 && slot < FurnaceSlotCount {
			st := f.Items[slot]
			return st, specFromStack(st), nil
		}
		if b, ok := s.BrewingStandAt(x, y, z); ok && slot >= 0 && slot < BrewingStandSlotCount {
			st := b.Items[slot]
			spec := specFromStack(st)
			if slot < 3 {
				spec.PotionType = s.GetBrewingSlotPotionType(x, y, z, slot)
			}
			return st, spec, nil
		}
		if lec, ok := s.GetLecternAt(dim, x, y, z); ok && lec != nil && slot == 0 {
			spec := specFromStack(lec.Book)
			spec.WritableBook = lec.Writable
			spec.WrittenBook = lec.Written
			return lec.Book, spec, nil
		}
		if slot >= 0 && slot < ChestSlotCount {
			st := s.ChestSlots(x, y, z)[slot]
			return st, specFromStack(st), nil
		}
		return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("block at (%d, %d, %d) is not a container", x, y, z)
	}
}

// SetBlockContainerSlotItem writes stack and spec into a block container
// (chest, furnace/blast_furnace/smoker, brewing stand, or lectern) at (x, y, z).
func (s *Server) SetBlockContainerSlotItem(dim string, x, y, z, slot int, stack world.ItemStack, spec ParsedItemSpec) error {
	if s == nil {
		return fmt.Errorf("server unavailable")
	}
	dim = world.NormalizeDimension(dim)
	var state uint16
	if cache := s.chunksForDimension(dim); cache != nil {
		state = cache.GetBlock(x, y, z)
	}

	switch {
	case IsChestBlock(state):
		if slot < 0 || slot >= ChestSlotCount {
			return fmt.Errorf("chest slot %d out of range [0..26]", slot)
		}
		s.SetChestSlot(x, y, z, slot, stack)
		return nil

	case IsFurnaceBlock(state):
		if slot < 0 || slot >= FurnaceSlotCount {
			return fmt.Errorf("furnace slot %d out of range [0..2]", slot)
		}
		s.SetFurnaceSlot(x, y, z, slot, stack)
		return nil

	case IsBrewingStandBlock(state):
		if slot < 0 || slot >= BrewingStandSlotCount {
			return fmt.Errorf("brewing stand slot %d out of range [0..4]", slot)
		}
		s.SetBrewingSlot(x, y, z, slot, stack, spec.PotionType)
		return nil

	case IsLecternBlock(state):
		if slot != 0 {
			return fmt.Errorf("lectern only supports container.0")
		}
		if stack.IsEmpty() {
			_, _, _, _ = s.RemoveLecternAt(dim, x, y, z)
			return nil
		}
		pageCount := int32(1)
		if spec.WrittenBook != nil && len(spec.WrittenBook.Pages) > 0 {
			pageCount = int32(len(spec.WrittenBook.Pages))
		} else if spec.WritableBook != nil && len(spec.WritableBook.Pages) > 0 {
			pageCount = int32(len(spec.WritableBook.Pages))
		}
		s.SetLecternAt(&LecternBlockEntity{
			Dimension: dim,
			X:         x,
			Y:         y,
			Z:         z,
			Book:      world.NewItemStack(stack.ResolvedItemID(), 1),
			Writable:  spec.WritableBook,
			Written:   spec.WrittenBook,
			Page:      0,
			PageCount: pageCount,
		})
		return nil

	default:
		if _, ok := s.FurnaceAt(x, y, z); ok && slot >= 0 && slot < FurnaceSlotCount {
			s.SetFurnaceSlot(x, y, z, slot, stack)
			return nil
		}
		if _, ok := s.BrewingStandAt(x, y, z); ok && slot >= 0 && slot < BrewingStandSlotCount {
			s.SetBrewingSlot(x, y, z, slot, stack, spec.PotionType)
			return nil
		}
		if slot >= 0 && slot < ChestSlotCount {
			s.SetChestSlot(x, y, z, slot, stack)
			return nil
		}
		return fmt.Errorf("block at (%d, %d, %d) is not a container", x, y, z)
	}
}

func specFromStack(st world.ItemStack) ParsedItemSpec {
	if st.IsEmpty() {
		return ParsedItemSpec{}
	}
	return ParsedItemSpec{
		ItemID:    st.ResolvedID(),
		NumericID: st.ResolvedItemID(),
	}
}

func specFromPlayerSlot(session *PlayerSession, slot int) (world.ItemStack, ParsedItemSpec) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return world.ItemStack{}, ParsedItemSpec{}
	}
	st := session.InventorySlot(slot)
	if st.IsEmpty() {
		return world.ItemStack{}, ParsedItemSpec{}
	}
	spec := ParsedItemSpec{
		ItemID:     st.ResolvedID(),
		NumericID:  st.ResolvedItemID(),
		Meta:       GetSlotItemMeta(session, slot),
		PotionType: GetSlotPotionType(session, slot),
	}
	if mid, ok := GetSlotMapID(session, slot); ok {
		spec.MapID = mid
		spec.HasMapID = true
	}
	if wb, ok := GetSlotWritableBook(session, slot); ok {
		spec.WritableBook = &wb
	}
	if wr, ok := GetSlotWrittenBook(session, slot); ok {
		spec.WrittenBook = &wr
	}
	return st, spec
}

func setPlayerSlotFromSpec(s *Server, session *PlayerSession, slot int, stack world.ItemStack, spec ParsedItemSpec) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	if stack.IsEmpty() || stack.Count <= 0 {
		session.SetInventorySlot(slot, world.ItemStack{})
		clearAllSlotMetadata(session, slot)
	} else {
		session.SetInventorySlot(slot, world.NewItemStack(stack.ResolvedItemID(), stack.Count))
		applySpecMetadataToSlot(session, slot, spec)
	}
	sendPlayerSlotUpdate(session, slot)
	if s != nil {
		s.TriggerInventoryChanged(session)
	}
}

// ApplyItemModifier applies an item modifier function (either JSON object/array
// or shorthand `set_count:<n>`, `set_damage:<d>`, `set_name:<name>`,
// `set_potion:<id>`, `filtered`) to (stack, spec).
func ApplyItemModifier(stack world.ItemStack, spec ParsedItemSpec, modifierRaw string) (world.ItemStack, ParsedItemSpec, error) {
	if stack.IsEmpty() {
		return world.ItemStack{}, ParsedItemSpec{}, fmt.Errorf("cannot modify an empty slot")
	}
	modStr := strings.TrimSpace(modifierRaw)
	if modStr == "" {
		return stack, spec, nil
	}

	// JSON item modifier object or array of modifiers.
	if strings.HasPrefix(modStr, "[") {
		var list []json.RawMessage
		if err := json.Unmarshal([]byte(modStr), &list); err != nil {
			return stack, spec, fmt.Errorf("invalid item modifier JSON array: %v", err)
		}
		var err error
		for _, elem := range list {
			stack, spec, err = ApplyItemModifier(stack, spec, string(elem))
			if err != nil {
				return stack, spec, err
			}
		}
		return stack, spec, nil
	}

	if strings.HasPrefix(modStr, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(modStr), &obj); err != nil {
			return stack, spec, fmt.Errorf("invalid item modifier JSON: %v", err)
		}
		fnName, _ := obj["function"].(string)
		fnCanon := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(fnName)), "minecraft:")
		switch fnCanon {
		case "set_count":
			if cntFloat, ok := obj["count"].(float64); ok {
				add, _ := obj["add"].(bool)
				newCount := int32(cntFloat)
				if add {
					newCount = stack.Count + newCount
				}
				maxSt := MaxStackSizeForSpec(spec)
				if newCount <= 0 {
					return world.ItemStack{}, ParsedItemSpec{}, nil
				}
				if newCount > maxSt {
					newCount = maxSt
				}
				stack.Count = newCount
			}
		case "set_damage":
			if dmgFloat, ok := obj["damage"].(float64); ok {
				maxDur := MaxItemDurability(spec.ItemID)
				if maxDur > 0 {
					add, _ := obj["add"].(bool)
					var newDmg int32
					if dmgFloat >= 0 && dmgFloat <= 1.0 && strings.Contains(modStr, ".") {
						// Vanilla set_damage fraction of remaining durability: (1 - fraction) * maxDur.
						remFrac := dmgFloat
						if add {
							curRem := 1.0 - float64(spec.Meta.Damage)/float64(maxDur)
							remFrac = curRem + dmgFloat
						}
						if remFrac < 0 {
							remFrac = 0
						} else if remFrac > 1 {
							remFrac = 1
						}
						newDmg = int32(math.Round((1.0 - remFrac) * float64(maxDur)))
					} else {
						newDmg = int32(dmgFloat)
						if add {
							newDmg += spec.Meta.Damage
						}
					}
					if newDmg < 0 {
						newDmg = 0
					} else if newDmg >= maxDur {
						newDmg = maxDur - 1
					}
					spec.Meta.Damage = newDmg
				}
			}
		case "set_name", "set_custom_name":
			if nameRaw, ok := obj["name"]; ok {
				switch v := nameRaw.(type) {
				case string:
					spec.Meta.CustomName = v
				case map[string]any:
					if b, err := json.Marshal(v); err == nil {
						if comp, err := ParseChatComponentJSON(string(b)); err == nil {
							spec.Meta.CustomName = comp.PlainText()
						}
					}
				}
			}
		case "set_potion":
			if idStr, ok := obj["id"].(string); ok {
				pCanon := canonicalItemName(idStr)
				if _, valid := PotionByID(pCanon); !valid {
					return stack, spec, fmt.Errorf("unknown potion %q", idStr)
				}
				spec.PotionType = pCanon
			}
		case "set_enchantments":
			if enchMap, ok := obj["enchantments"].(map[string]any); ok {
				add, _ := obj["add"].(bool)
				if !add {
					spec.Meta.Enchantments = nil
				}
				for k, v := range enchMap {
					def, valid := EnchantmentByID(k)
					if !valid {
						return stack, spec, fmt.Errorf("unknown enchantment %q", k)
					}
					if lf, ok := v.(float64); ok {
						lvl := int(lf)
						if add {
							lvl += spec.Meta.EnchantmentLevel(def.ID)
						}
						spec.Meta.SetEnchantment(def.ID, lvl)
					}
				}
			}
		case "set_components":
			if comps, ok := obj["components"].(map[string]any); ok {
				var parts []string
				for k, v := range comps {
					rawBytes, _ := json.Marshal(v)
					parts = append(parts, fmt.Sprintf("%s=%s", k, string(rawBytes)))
				}
				if err := parseItemComponentsBracket(&spec, strings.Join(parts, ",")); err != nil {
					return stack, spec, err
				}
			}
		case "filtered", "reference", "sequence":
			// No-op pass-through when sub-modifier is omitted.
		default:
			return stack, spec, fmt.Errorf("unknown item modifier function %q", fnName)
		}
		return stack, spec, nil
	}

	// Shorthand/resource modifier names (e.g. "minecraft:set_count:5", "set_damage:12", "set_name:Hero").
	short := strings.TrimPrefix(modStr, "minecraft:")
	switch {
	case strings.HasPrefix(short, "set_count:"):
		n, err := strconv.ParseInt(strings.TrimPrefix(short, "set_count:"), 10, 32)
		if err != nil || n < 0 {
			return stack, spec, fmt.Errorf("invalid set_count value in %q", modifierRaw)
		}
		if n == 0 {
			return world.ItemStack{}, ParsedItemSpec{}, nil
		}
		maxSt := MaxStackSizeForSpec(spec)
		if int32(n) > maxSt {
			n = int64(maxSt)
		}
		stack.Count = int32(n)
		return stack, spec, nil

	case strings.HasPrefix(short, "set_damage:"):
		d, err := strconv.ParseInt(strings.TrimPrefix(short, "set_damage:"), 10, 32)
		if err != nil || d < 0 {
			return stack, spec, fmt.Errorf("invalid set_damage value in %q", modifierRaw)
		}
		spec.Meta.Damage = int32(d)
		return stack, spec, nil

	case strings.HasPrefix(short, "set_name:"):
		spec.Meta.CustomName = trimMatchingQuotes(strings.TrimPrefix(short, "set_name:"))
		return stack, spec, nil

	case strings.HasPrefix(short, "set_potion:"):
		pCanon := canonicalItemName(strings.TrimPrefix(short, "set_potion:"))
		if _, ok := PotionByID(pCanon); !ok {
			return stack, spec, fmt.Errorf("unknown potion %q", pCanon)
		}
		spec.PotionType = pCanon
		return stack, spec, nil
	}

	return stack, spec, fmt.Errorf("unknown item modifier %q", modifierRaw)
}

// HandleItemCommand implements the vanilla 26.1.2 /item command:
//   - /item replace block <x> <y> <z> <slot> with <item> [<count>]
//   - /item replace entity <targets> <slot> with <item> [<count>]
//   - /item replace (block <x> <y> <z>|entity <targets>) <slot> from (block <srcX> <srcY> <srcZ>|entity <srcTargets>) <srcSlot> [<modifier>]
//   - /item modify (block <x> <y> <z>|entity <targets>) <slot> <modifier>
func (s *Server) HandleItemCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 4 {
		return "Usage: /item (replace|modify) (block <x> <y> <z>|entity <targets>) <slot> ..."
	}

	dim := world.DimensionOverworld
	if sender != nil {
		dim = world.NormalizeDimension(sender.Dimension())
	}

	action := strings.ToLower(strings.TrimSpace(args[0]))
	targetKind := strings.ToLower(strings.TrimSpace(args[1]))

	var (
		isBlockTarget bool
		bx, by, bz    int
		entityTargets []*PlayerSession
		slotToken     string
		rest          []string
	)

	switch targetKind {
	case "block":
		if len(args) < 6 {
			return "Usage: /item (replace|modify) block <x> <y> <z> <slot> ..."
		}
		var err error
		bx, by, bz, err = parseCommandBlockPos(sender, args[2:5])
		if err != nil {
			return fmt.Sprintf("Invalid block position: %v", err)
		}
		isBlockTarget = true
		slotToken = args[5]
		rest = args[6:]

	case "entity":
		if len(args) < 4 {
			return "Usage: /item (replace|modify) entity <targets> <slot> ..."
		}
		entityTargets = s.ResolveCommandTargets(sender, args[2])
		if len(entityTargets) == 0 {
			return fmt.Sprintf("No target was found matching %q", args[2])
		}
		slotToken = args[3]
		rest = args[4:]

	default:
		return "Usage: /item (replace|modify) (block|entity) ..."
	}

	switch action {
	case "modify":
		if len(rest) == 0 {
			return "Usage: /item modify (block <x> <y> <z>|entity <targets>) <slot> <modifier>"
		}
		modRaw := strings.Join(rest, " ")
		if isBlockTarget {
			slotIdx, err := ParseBlockContainerSlot(slotToken)
			if err != nil {
				return err.Error()
			}
			curStack, curSpec, err := s.GetBlockContainerSlotItem(dim, bx, by, bz, slotIdx)
			if err != nil {
				return err.Error()
			}
			newStack, newSpec, err := ApplyItemModifier(curStack, curSpec, modRaw)
			if err != nil {
				return fmt.Sprintf("Failed to modify block slot: %v", err)
			}
			if err := s.SetBlockContainerSlotItem(dim, bx, by, bz, slotIdx, newStack, newSpec); err != nil {
				return err.Error()
			}
			return fmt.Sprintf("Modified item in (%d, %d, %d) slot %s", bx, by, bz, slotToken)
		}

		modified := 0
		var lastErr error
		for _, target := range entityTargets {
			slotIdx, err := ResolvePlayerInventorySlot(target, slotToken)
			if err != nil {
				return err.Error()
			}
			curStack, curSpec := specFromPlayerSlot(target, slotIdx)
			newStack, newSpec, err := ApplyItemModifier(curStack, curSpec, modRaw)
			if err != nil {
				lastErr = err
				continue
			}
			setPlayerSlotFromSpec(s, target, slotIdx, newStack, newSpec)
			modified++
		}
		if modified == 0 {
			if lastErr != nil {
				return fmt.Sprintf("Failed to modify slot: %v", lastErr)
			}
			return "No items were modified"
		}
		return fmt.Sprintf("Modified slot %s on %d entity(s)", slotToken, modified)

	case "replace":
		if len(rest) == 0 {
			return "Usage: /item replace ... (with <item> [<count>] | from (block|entity) ...)"
		}
		subMode := strings.ToLower(strings.TrimSpace(rest[0]))
		var (
			srcStack world.ItemStack
			srcSpec  ParsedItemSpec
		)

		switch subMode {
		case "with":
			if len(rest) < 2 || len(rest) > 3 {
				return "Usage: /item replace ... with <item> [<count>]"
			}
			parsed, err := ParseItemArgument(rest[1])
			if err != nil {
				return fmt.Sprintf("Invalid item: %v", err)
			}
			maxSt := MaxStackSizeForSpec(parsed)
			count := int32(1)
			if len(rest) == 3 {
				n, err := strconv.ParseInt(rest[2], 10, 32)
				if err != nil || n < 1 || int32(n) > maxSt {
					return fmt.Sprintf("Invalid count %q: must be between 1 and %d", rest[2], maxSt)
				}
				count = int32(n)
			}
			srcSpec = parsed
			srcStack = world.NewItemStack(parsed.NumericID, count)

		case "from":
			if len(rest) < 3 {
				return "Usage: /item replace ... from (block <x> <y> <z>|entity <source>) <slot> [<modifier>]"
			}
			srcKind := strings.ToLower(strings.TrimSpace(rest[1]))
			var modTail []string
			switch srcKind {
			case "block":
				if len(rest) < 6 {
					return "Usage: /item replace ... from block <x> <y> <z> <slot> [<modifier>]"
				}
				sx, sy, sz, err := parseCommandBlockPos(sender, rest[2:5])
				if err != nil {
					return fmt.Sprintf("Invalid source block position: %v", err)
				}
				sSlot, err := ParseBlockContainerSlot(rest[5])
				if err != nil {
					return err.Error()
				}
				srcStack, srcSpec, err = s.GetBlockContainerSlotItem(dim, sx, sy, sz, sSlot)
				if err != nil {
					return err.Error()
				}
				modTail = rest[6:]

			case "entity":
				if len(rest) < 4 {
					return "Usage: /item replace ... from entity <source> <slot> [<modifier>]"
				}
				srcs := s.ResolveCommandTargets(sender, rest[2])
				if len(srcs) != 1 {
					return fmt.Sprintf("Source selector %q must match exactly one entity", rest[2])
				}
				sSlot, err := ResolvePlayerInventorySlot(srcs[0], rest[3])
				if err != nil {
					return err.Error()
				}
				srcStack, srcSpec = specFromPlayerSlot(srcs[0], sSlot)
				modTail = rest[4:]

			default:
				return "Usage: /item replace ... from (block|entity) ..."
			}

			if len(modTail) > 0 && !srcStack.IsEmpty() {
				var err error
				srcStack, srcSpec, err = ApplyItemModifier(srcStack, srcSpec, strings.Join(modTail, " "))
				if err != nil {
					return fmt.Sprintf("Failed to apply item modifier: %v", err)
				}
			}

		default:
			return "Usage: /item replace ... (with|from) ..."
		}

		if isBlockTarget {
			slotIdx, err := ParseBlockContainerSlot(slotToken)
			if err != nil {
				return err.Error()
			}
			if err := s.SetBlockContainerSlotItem(dim, bx, by, bz, slotIdx, srcStack, srcSpec); err != nil {
				return err.Error()
			}
			itemName := "minecraft:air"
			if !srcStack.IsEmpty() {
				itemName = srcStack.ResolvedID()
			}
			return fmt.Sprintf("Replaced slot %s at (%d, %d, %d) with [%s]", slotToken, bx, by, bz, itemName)
		}

		for _, target := range entityTargets {
			slotIdx, err := ResolvePlayerInventorySlot(target, slotToken)
			if err != nil {
				return err.Error()
			}
			setPlayerSlotFromSpec(s, target, slotIdx, srcStack, srcSpec)
		}
		itemName := "minecraft:air"
		if !srcStack.IsEmpty() {
			itemName = srcStack.ResolvedID()
		}
		if len(entityTargets) == 1 {
			return fmt.Sprintf("Replaced slot %s on %s with [%s]", slotToken, entityTargets[0].Profile.Name, itemName)
		}
		return fmt.Sprintf("Replaced slot %s on %d entities with [%s]", slotToken, len(entityTargets), itemName)

	default:
		return "Usage: /item (replace|modify) ..."
	}
}
