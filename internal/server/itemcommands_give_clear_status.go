package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"regionio/internal/world"
)

// GivePlayerItemSpec adds count items described by spec to session's inventory,
// spawning any overflow as dropped item entities at the player's location.
func (s *Server) GivePlayerItemSpec(session *PlayerSession, spec ParsedItemSpec, count int32) int32 {
	if s == nil || session == nil || count <= 0 || spec.NumericID <= 0 {
		return 0
	}
	maxStack := MaxStackSizeForSpec(spec)
	hasCustomMeta := !spec.Meta.IsEmpty() || spec.Trim.IsValid() || spec.PotionType != "" || spec.HasMapID || spec.WritableBook != nil || spec.WrittenBook != nil

	remaining := count
	var changedSlots []int

	// 1. Merge into existing compatible stacks (hotbar 36..44, then main 9..35) when stackable and no custom metadata.
	if maxStack > 1 && !hasCustomMeta {
		for _, r := range [][2]int{{world.HotbarContainerOffset, world.HotbarContainerOffset + world.HotbarSlotCount}, {9, world.HotbarContainerOffset}} {
			for slot := r[0]; slot < r[1] && remaining > 0; slot++ {
				cur := session.InventorySlot(slot)
				if cur.IsEmpty() || cur.ResolvedItemID() != spec.NumericID || cur.Count >= maxStack || slotHasCustomMetadata(session, slot) {
					continue
				}
				space := maxStack - cur.Count
				take := remaining
				if take > space {
					take = space
				}
				session.SetInventorySlot(slot, world.NewItemStack(spec.NumericID, cur.Count+take))
				remaining -= take
				changedSlots = append(changedSlots, slot)
			}
		}
	}

	// 2. Place into empty slots (hotbar 36..44, then main 9..35).
	for _, r := range [][2]int{{world.HotbarContainerOffset, world.HotbarContainerOffset + world.HotbarSlotCount}, {9, world.HotbarContainerOffset}} {
		for slot := r[0]; slot < r[1] && remaining > 0; slot++ {
			if !session.InventorySlot(slot).IsEmpty() {
				continue
			}
			take := remaining
			if take > maxStack {
				take = maxStack
			}
			session.SetInventorySlot(slot, world.NewItemStack(spec.NumericID, take))
			applySpecMetadataToSlot(session, slot, spec)
			remaining -= take
			changedSlots = append(changedSlots, slot)
		}
	}

	for _, slot := range changedSlots {
		sendPlayerSlotUpdate(session, slot)
	}

	snap := session.Snapshot()
	// 3. Drop any remaining overflow at the player's feet.
	for remaining > 0 {
		dropCount := remaining
		if dropCount > maxStack {
			dropCount = maxStack
		}
		remaining -= dropCount
		entID, _ := s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, world.NewItemStack(spec.NumericID, dropCount))
		if entID != 0 && spec.HasMapID {
			s.AssociateDroppedMapEntity(entID, spec.MapID)
		}
	}

	if len(changedSlots) > 0 {
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.item.pickup", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.2, 1.4, 0))
	}
	s.TriggerInventoryChanged(session)
	s.UnlockRecipesForItem(session, world.NewItemStack(spec.NumericID, 1))
	return count
}

// --- 1. /give <targets> <item> [<count>] ---

// HandleGiveCommand implements the vanilla 26.1.2 /give command:
//
//	/give <targets> <item> [<count>]
func (s *Server) HandleGiveCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 2 || len(args) > 3 {
		return "Usage: /give <targets> <item> [<count>]"
	}
	targets := s.ResolveCommandTargets(sender, args[0])
	if len(targets) == 0 {
		return fmt.Sprintf("No player was found matching %q", args[0])
	}
	spec, err := ParseItemArgument(args[1])
	if err != nil {
		return fmt.Sprintf("Invalid item: %v", err)
	}

	maxAllowed := MaxStackSizeForSpec(spec) * MaxGiveItemCountMultiplier
	count := int32(1)
	if len(args) == 3 {
		parsedCount, err := strconv.ParseInt(args[2], 10, 32)
		if err != nil || parsedCount < 1 {
			return fmt.Sprintf("Invalid count %q: must be at least 1", args[2])
		}
		if int32(parsedCount) > maxAllowed {
			return fmt.Sprintf("Can't give more than %d of %s", maxAllowed, spec.ItemID)
		}
		count = int32(parsedCount)
	}

	for _, target := range targets {
		s.GivePlayerItemSpec(target, spec, count)
	}

	if len(targets) == 1 {
		return fmt.Sprintf("Gave %d [%s] to %s", count, spec.ItemID, targets[0].Profile.Name)
	}
	return fmt.Sprintf("Gave %d [%s] to %d players", count, spec.ItemID, len(targets))
}

// --- 2. /clear [<targets>] [<item>] [<maxCount>] ---

func slotMatchesClearFilter(session *PlayerSession, slot int, st world.ItemStack, filter *ParsedItemSpec) bool {
	if st.IsEmpty() {
		return false
	}
	if filter == nil {
		return true
	}
	if st.ResolvedItemID() != filter.NumericID {
		return false
	}
	meta := GetSlotItemMeta(session, slot)
	if filter.HasDamageSpec && meta.Damage != filter.Meta.Damage {
		return false
	}
	if filter.HasNameSpec && meta.CustomName != filter.Meta.CustomName {
		return false
	}
	if filter.HasEnchSpec {
		for k, wantLvl := range filter.Meta.Enchantments {
			if meta.EnchantmentLevel(k) != wantLvl {
				return false
			}
		}
	}
	if filter.HasPotionSpec {
		if GetSlotPotionType(session, slot) != filter.PotionType {
			return false
		}
	}
	if filter.HasMapID {
		if mid, ok := GetSlotMapID(session, slot); !ok || mid != filter.MapID {
			return false
		}
	}
	if filter.HasTrimSpec {
		if trim, ok := GetSlotArmorTrim(session, slot); !ok || trim != filter.Trim {
			return false
		}
	}
	return true
}

// ClearPlayerInventory clears or counts matching items in session's inventory.
// When maxCount == 0, no items are removed and the total matching item count is returned.
// When maxCount < 0, all matching items are removed.
func (s *Server) ClearPlayerInventory(session *PlayerSession, filter *ParsedItemSpec, maxCount int32) int32 {
	if session == nil {
		return 0
	}

	// Standard clear order: main inventory + hotbar (9..44), armor (5..8), offhand (45), crafting grid (1..4), cursor.
	slotOrder := make([]int, 0, world.PlayerInventorySlots)
	for i := 9; i < 45; i++ {
		slotOrder = append(slotOrder, i)
	}
	for i := 5; i <= 8; i++ {
		slotOrder = append(slotOrder, i)
	}
	slotOrder = append(slotOrder, 45)
	for i := 1; i <= 4; i++ {
		slotOrder = append(slotOrder, i)
	}

	if maxCount == 0 {
		var total int32
		for _, slot := range slotOrder {
			st := session.InventorySlot(slot)
			if slotMatchesClearFilter(session, slot, st, filter) {
				total += st.Count
			}
		}
		carried := session.CarriedItem()
		if !carried.IsEmpty() && (filter == nil || carried.ResolvedItemID() == filter.NumericID) {
			total += carried.Count
		}
		return total
	}

	remaining := maxCount // negative means unlimited
	var removed int32
	var changedSlots []int

	for _, slot := range slotOrder {
		if remaining == 0 {
			break
		}
		st := session.InventorySlot(slot)
		if !slotMatchesClearFilter(session, slot, st, filter) {
			continue
		}
		take := st.Count
		if remaining > 0 && take > remaining {
			take = remaining
		}
		newCount := st.Count - take
		if newCount <= 0 {
			session.SetInventorySlot(slot, world.ItemStack{})
			clearAllSlotMetadata(session, slot)
		} else {
			session.SetInventorySlot(slot, world.NewItemStack(st.ResolvedItemID(), newCount))
		}
		removed += take
		if remaining > 0 {
			remaining -= take
		}
		changedSlots = append(changedSlots, slot)
	}

	if remaining != 0 {
		carried := session.CarriedItem()
		if !carried.IsEmpty() && (filter == nil || carried.ResolvedItemID() == filter.NumericID) {
			take := carried.Count
			if remaining > 0 && take > remaining {
				take = remaining
			}
			newCount := carried.Count - take
			if newCount <= 0 {
				session.SetCarriedItem(world.ItemStack{})
			} else {
				session.SetCarriedItem(world.NewItemStack(carried.ResolvedItemID(), newCount))
			}
			removed += take
		}
	}

	for _, slot := range changedSlots {
		sendPlayerSlotUpdate(session, slot)
	}
	if s != nil && removed > 0 {
		s.TriggerInventoryChanged(session)
	}
	return removed
}

// HandleClearCommand implements the vanilla 26.1.2 /clear command:
//
//	/clear [<targets>] [<item>] [<maxCount>]
func (s *Server) HandleClearCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) > 3 {
		return "Usage: /clear [<targets>] [<item>] [<maxCount>]"
	}

	var targets []*PlayerSession
	if len(args) == 0 {
		if sender == nil {
			return "Usage: /clear <targets> [<item>] [<maxCount>]"
		}
		targets = []*PlayerSession{sender}
	} else {
		targets = s.ResolveCommandTargets(sender, args[0])
		if len(targets) == 0 {
			return fmt.Sprintf("No player was found matching %q", args[0])
		}
	}

	var filter *ParsedItemSpec
	if len(args) >= 2 && args[1] != "*" {
		parsed, err := ParseItemArgument(args[1])
		if err != nil {
			return fmt.Sprintf("Invalid item: %v", err)
		}
		filter = &parsed
	}

	maxCount := int32(-1)
	if len(args) == 3 {
		n, err := strconv.ParseInt(args[2], 10, 32)
		if err != nil || n < -1 {
			return fmt.Sprintf("Invalid maxCount %q: must be >= -1", args[2])
		}
		maxCount = int32(n)
	}

	var total int32
	for _, t := range targets {
		total += s.ClearPlayerInventory(t, filter, maxCount)
	}

	if total == 0 {
		if len(targets) == 1 {
			return fmt.Sprintf("No items were found on player %s", targets[0].Profile.Name)
		}
		return fmt.Sprintf("No items were found on %d players", len(targets))
	}
	if maxCount == 0 {
		if len(targets) == 1 {
			return fmt.Sprintf("Found %d matching item(s) on player %s", total, targets[0].Profile.Name)
		}
		return fmt.Sprintf("Found %d matching item(s) on %d players", total, len(targets))
	}
	if len(targets) == 1 {
		return fmt.Sprintf("Removed %d item(s) from player %s", total, targets[0].Profile.Name)
	}
	return fmt.Sprintf("Removed %d item(s) from %d players", total, len(targets))
}

// --- 3. /effect (give | clear) ---

// HandleEffectCommand implements the vanilla 26.1.2 /effect command:
//   - /effect clear [<targets>] [<effect>]
//   - /effect give <targets> <effect> [<seconds>|infinite] [<amplifier>] [<hideParticles>]
func (s *Server) HandleEffectCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) == 0 {
		return "Usage: /effect (clear|give) ..."
	}

	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "clear":
		if len(args) > 3 {
			return "Usage: /effect clear [<targets>] [<effect>]"
		}
		var targets []*PlayerSession
		if len(args) == 1 {
			if sender == nil {
				return "Usage: /effect clear <targets> [<effect>]"
			}
			targets = []*PlayerSession{sender}
		} else {
			targets = s.ResolveCommandTargets(sender, args[1])
			if len(targets) == 0 {
				return fmt.Sprintf("No target was found matching %q", args[1])
			}
		}

		if len(args) == 3 {
			def, ok := MobEffectByID(args[2])
			if !ok {
				return fmt.Sprintf("Unknown status effect %q", args[2])
			}
			removed := 0
			for _, t := range targets {
				if s.RemovePlayerEffect(t, def.ID) {
					removed++
				}
			}
			if removed == 0 {
				return fmt.Sprintf("Target(s) do not have effect %s", def.ID)
			}
			if len(targets) == 1 {
				return fmt.Sprintf("Removed effect %s from %s", def.ID, targets[0].Profile.Name)
			}
			return fmt.Sprintf("Removed effect %s from %d targets", def.ID, removed)
		}

		totalCleared := 0
		for _, t := range targets {
			totalCleared += s.ClearPlayerEffects(t)
		}
		if totalCleared == 0 {
			return "Target has no effects to remove"
		}
		if len(targets) == 1 {
			return fmt.Sprintf("Removed every effect from %s", targets[0].Profile.Name)
		}
		return fmt.Sprintf("Removed every effect from %d targets", len(targets))

	case "give":
		if len(args) < 3 || len(args) > 6 {
			return "Usage: /effect give <targets> <effect> [<seconds>|infinite] [<amplifier>] [<hideParticles>]"
		}
		targets := s.ResolveCommandTargets(sender, args[1])
		if len(targets) == 0 {
			return fmt.Sprintf("No target was found matching %q", args[1])
		}
		def, ok := MobEffectByID(args[2])
		if !ok {
			return fmt.Sprintf("Unknown status effect %q", args[2])
		}

		// Default duration: 30 seconds (600 ticks) for normal effects, 1 tick for instantaneous effects.
		durationTicks := int32(600)
		if def.Instantaneous {
			durationTicks = 1
		}
		if len(args) >= 4 {
			durArg := strings.ToLower(strings.TrimSpace(args[3]))
			if durArg == "infinite" {
				durationTicks = InfiniteEffectDuration
			} else {
				sec, err := strconv.ParseInt(durArg, 10, 32)
				if err != nil || sec < 0 || sec > 1000000 {
					return fmt.Errorf("Invalid duration %q: must be 'infinite' or 0..1000000 seconds", args[3]).Error()
				}
				if def.Instantaneous {
					if sec == 0 {
						durationTicks = 0
					} else {
						durationTicks = int32(sec)
					}
				} else {
					durationTicks = int32(sec) * 20
				}
			}
		}

		amplifier := int32(0)
		if len(args) >= 5 {
			amp, err := strconv.ParseInt(args[4], 10, 32)
			if err != nil || amp < 0 || amp > 255 {
				return fmt.Sprintf("Invalid amplifier %q: must be between 0 and 255", args[4])
			}
			amplifier = int32(amp)
		}

		hideParticles := false
		if len(args) == 6 {
			hp, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(args[5])))
			if err != nil {
				return fmt.Sprintf("Invalid hideParticles flag %q: expected true or false", args[5])
			}
			hideParticles = hp
		}

		inst := StatusEffectInstance{
			ID:            def.ID,
			Amplifier:     amplifier,
			Duration:      durationTicks,
			Ambient:       false,
			ShowParticles: !hideParticles,
			ShowIcon:      true,
		}

		applied := 0
		for _, t := range targets {
			if durationTicks == 0 {
				if s.RemovePlayerEffect(t, def.ID) {
					applied++
				}
				continue
			}
			if s.ApplyPlayerEffect(t, inst) {
				applied++
			}
		}
		if applied == 0 {
			return fmt.Sprintf("Unable to apply effect %s (target is immune or has a stronger effect)", def.ID)
		}
		if len(targets) == 1 {
			return fmt.Sprintf("Applied effect %s to %s", def.ID, targets[0].Profile.Name)
		}
		return fmt.Sprintf("Applied effect %s to %d targets", def.ID, applied)

	default:
		return "Usage: /effect (clear|give) ..."
	}
}

// --- 4. /enchant <targets> <enchantment> [<level>] ---

// EnchantPlayerHeldItem enchants the item in session's main hand with
// (enchantID, level), enforcing vanilla /enchant rules (item compatibility,
// level <= MaxLevel, and mutual-exclusivity with existing enchantments).
func (s *Server) EnchantPlayerHeldItem(session *PlayerSession, enchantID string, level int) error {
	if session == nil {
		return fmt.Errorf("no target player")
	}
	def, ok := EnchantmentByID(enchantID)
	if !ok {
		return fmt.Errorf("unknown enchantment %q", enchantID)
	}
	if level < 1 {
		return fmt.Errorf("level %d must be at least 1", level)
	}
	if level > def.MaxLevel {
		return fmt.Errorf("%d is higher than the maximum level of %d supported by %s", level, def.MaxLevel, def.ID)
	}

	sel := int(session.SelectedSlot())
	if sel < 0 || sel >= world.HotbarSlotCount {
		sel = 0
	}
	slot := world.HotbarContainerOffset + sel
	held := session.InventorySlot(slot)
	if held.IsEmpty() {
		return fmt.Errorf("%s is not holding any item", session.Profile.Name)
	}

	itemName := held.ResolvedID()
	if !CanEnchantItem(def.ID, itemName, true) {
		return fmt.Errorf("%s cannot support enchantment %s", itemName, def.ID)
	}
	if held.Count != 1 {
		return fmt.Errorf("%s cannot be enchanted when stacked", itemName)
	}

	meta := GetSlotItemMeta(session, slot)
	for existingID, existingLvl := range meta.Enchantments {
		if existingLvl <= 0 {
			continue
		}
		if canonicalEnchantmentID(existingID) == def.ID {
			continue
		}
		if !AreEnchantmentsCompatible(def.ID, existingID) {
			return fmt.Errorf("%s is incompatible with %s", def.ID, existingID)
		}
	}

	meta.SetEnchantment(def.ID, level)
	if itemName == "minecraft:book" {
		if eb := world.NewNamedItemStack("minecraft:enchanted_book", 1); !eb.IsEmpty() {
			session.SetInventorySlot(slot, eb)
		}
	}
	SetSlotItemMeta(session, slot, meta)
	sendPlayerSlotUpdate(session, slot)
	if s != nil {
		s.TriggerEnchantedItem(session)
	}
	return nil
}

// HandleEnchantCommand implements the vanilla 26.1.2 /enchant command:
//
//	/enchant <targets> <enchantment> [<level>]
func (s *Server) HandleEnchantCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 2 || len(args) > 3 {
		return "Usage: /enchant <targets> <enchantment> [<level>]"
	}
	targets := s.ResolveCommandTargets(sender, args[0])
	if len(targets) == 0 {
		return fmt.Sprintf("No target was found matching %q", args[0])
	}
	def, ok := EnchantmentByID(args[1])
	if !ok {
		return fmt.Sprintf("Unknown enchantment %q", args[1])
	}
	level := 1
	if len(args) == 3 {
		lvl, err := strconv.Atoi(args[2])
		if err != nil || lvl < 1 {
			return fmt.Sprintf("Invalid enchantment level %q: must be >= 1", args[2])
		}
		if lvl > def.MaxLevel {
			return fmt.Sprintf("%d is higher than the maximum level of %d supported by that enchantment", lvl, def.MaxLevel)
		}
		level = lvl
	}

	var succeeded int
	var lastErr error
	for _, t := range targets {
		if err := s.EnchantPlayerHeldItem(t, def.ID, level); err != nil {
			lastErr = err
		} else {
			succeeded++
		}
	}
	if succeeded == 0 {
		if lastErr != nil {
			return fmt.Sprintf("Could not enchant item: %v", lastErr)
		}
		return "Nothing changed; targets either hold no item or the enchantment could not be applied"
	}
	if len(targets) == 1 {
		return fmt.Sprintf("Applied enchantment %s %d to %s's item", def.ID, level, targets[0].Profile.Name)
	}
	return fmt.Sprintf("Applied enchantment %s %d to %d entities", def.ID, level, succeeded)
}
