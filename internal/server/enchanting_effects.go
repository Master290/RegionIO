package server

import (
	"math"
	"math/rand"
	"strings"
	"sync"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Equipment break ClientboundEntityEventPacket (0x22) status codes (LivingEntity.entityEventForEquipmentBreak in 26.1.2).
const (
	EntityEventMainHandBreak byte = 47
	EntityEventOffHandBreak  byte = 48
	EntityEventHeadBreak     byte = 49
	EntityEventChestBreak    byte = 50
	EntityEventLegsBreak     byte = 51
	EntityEventFeetBreak     byte = 52
)

// MaxItemDurability returns the maximum durability of a vanilla 26.1.2 tool,
// weapon, or armor item, or 0 if the item does not have durability.
func MaxItemDurability(itemName string) int32 {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	if name == "" {
		return 0
	}

	// Tools & melee weapons by material tier.
	toolTiers := map[string]int32{
		"wooden_":    59,
		"stone_":     131,
		"copper_":    190,
		"iron_":      250,
		"golden_":    32,
		"diamond_":   1561,
		"netherite_": 2031,
	}
	for prefix, dur := range toolTiers {
		if strings.HasPrefix(name, prefix) {
			rest := strings.TrimPrefix(name, prefix)
			switch rest {
			case "sword", "pickaxe", "axe", "shovel", "hoe", "spear":
				return dur
			}
		}
	}

	// Armor pieces by material multiplier * base slot factor [11, 16, 15, 13].
	armorMultipliers := map[string]int32{
		"leather_":   5,
		"golden_":    7,
		"copper_":    11,
		"chainmail_": 15,
		"iron_":      15,
		"diamond_":   33,
		"netherite_": 37,
	}
	for prefix, mult := range armorMultipliers {
		if strings.HasPrefix(name, prefix) {
			switch strings.TrimPrefix(name, prefix) {
			case "helmet":
				return 11 * mult
			case "chestplate":
				return 16 * mult
			case "leggings":
				return 15 * mult
			case "boots":
				return 13 * mult
			}
		}
	}

	switch name {
	case "turtle_helmet":
		return 275
	case "bow":
		return 384
	case "crossbow":
		return 465
	case "trident":
		return 250
	case "mace":
		return 500
	case "shield":
		return 336
	case "elytra":
		return 432
	case "shears":
		return 238
	case "flint_and_steel", "fishing_rod", "brush", "wolf_armor":
		return 64
	case "carrot_on_a_stick":
		return 25
	case "warped_fungus_on_a_stick":
		return 100
	default:
		return 0
	}
}

// IsArmorItem reports whether itemName is a wearable armor piece.
func IsArmorItem(itemName string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	return name == "turtle_helmet" ||
		strings.HasSuffix(name, "_helmet") ||
		strings.HasSuffix(name, "_chestplate") ||
		strings.HasSuffix(name, "_leggings") ||
		strings.HasSuffix(name, "_boots")
}

// IsDamageableItem reports whether itemName has finite durability.
func IsDamageableItem(itemName string) bool {
	return MaxItemDurability(itemName) > 0
}

// DamageItem applies amount points of durability wear to stack/meta, respecting
// minecraft:unbreaking. When durability is exhausted, stack is cleared and
// broke is returned as true.
func DamageItem(stack world.ItemStack, meta ItemMeta, amount int32, rng *rand.Rand) (world.ItemStack, ItemMeta, bool) {
	if stack.IsEmpty() || amount <= 0 {
		return stack, meta, false
	}
	itemName := stack.ResolvedID()
	maxDur := MaxItemDurability(itemName)
	if maxDur <= 0 {
		return stack, meta, false
	}

	outMeta := meta.Clone()
	unbreaking := outMeta.EnchantmentLevel("minecraft:unbreaking")
	isArmor := IsArmorItem(itemName)

	var applied int32
	for i := int32(0); i < amount; i++ {
		if unbreaking > 0 && shouldIgnoreDurabilityDamage(unbreaking, isArmor, rng) {
			continue
		}
		applied++
	}
	if applied <= 0 {
		return stack, outMeta, false
	}

	outMeta.Damage += applied
	if outMeta.Damage >= maxDur {
		return world.ItemStack{}, ItemMeta{}, true
	}
	return stack, outMeta, false
}

func shouldIgnoreDurabilityDamage(unbreakingLevel int, isArmor bool, rng *rand.Rand) bool {
	if unbreakingLevel <= 0 {
		return false
	}
	// Vanilla Unbreaking:
	// - Armor: 60% + 40%/(level+1) chance to take damage (i.e. ignored only if
	//   rng.Float64() >= 0.6 && rng.Intn(level+1) > 0).
	// - Tools/weapons: 1/(level+1) chance to take damage (ignored if rng.Intn(level+1) > 0).
	if rng == nil {
		// Deterministic fallback when nil rng is passed: reduce damage on odd levels.
		return !isArmor
	}
	if isArmor && rng.Float64() < 0.6 {
		return false
	}
	return rng.Intn(unbreakingLevel+1) > 0
}

var (
	durabilityRngMu sync.Mutex
	durabilityRng   = rand.New(rand.NewSource(time.Now().UnixNano()))
)

func nextServerDurabilityRand() *rand.Rand {
	durabilityRngMu.Lock()
	seed := durabilityRng.Int63()
	durabilityRngMu.Unlock()
	return rand.New(rand.NewSource(seed))
}

// DamagePlayerItem applies durability damage to the item in session's inventory
// slot, breaking and removing the item when its durability reaches MaxItemDurability.
func (s *Server) DamagePlayerItem(session *PlayerSession, slot int, amount int32) bool {
	return s.DamagePlayerItemWithRand(session, slot, amount, nextServerDurabilityRand())
}

func equipmentBreakEventForSlot(session *PlayerSession, slot int) byte {
	switch slot {
	case OffHandContainerSlot:
		return EntityEventOffHandBreak
	case ArmorSlotHead:
		return EntityEventHeadBreak
	case ArmorSlotChest:
		return EntityEventChestBreak
	case ArmorSlotLegs:
		return EntityEventLegsBreak
	case ArmorSlotFeet:
		return EntityEventFeetBreak
	default:
		if session != nil && slot == session.HeldInventorySlot() {
			return EntityEventMainHandBreak
		}
		return EntityEventMainHandBreak
	}
}

// DamagePlayerItemWithRand applies durability damage using rng for Unbreaking rolls.
func (s *Server) DamagePlayerItemWithRand(session *PlayerSession, slot int, amount int32, rng *rand.Rand) bool {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots || amount <= 0 {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative {
		return false
	}
	stack := session.InventorySlot(slot)
	if stack.IsEmpty() {
		return false
	}
	meta := GetSlotItemMeta(session, slot)
	newStack, newMeta, broke := DamageItem(stack, meta, amount, rng)
	if !broke && newMeta.Damage == meta.Damage {
		return false
	}
	session.SetInventorySlot(slot, newStack)
	SetSlotItemMeta(session, slot, newMeta)
	if broke {
		clearAllSlotMetadata(session, slot)
	}
	if s != nil {
		syncRemotePlayerInventorySlot(s, session, slot)
	}
	if session.send != nil {
		sendPlayerSlotUpdate(session, slot)
	}
	if broke && s != nil {
		evByte := equipmentBreakEventForSlot(session, slot)
		evPkt := EncodeEntityEventPacket(snap.EntityID, evByte)
		if session.send != nil {
			_ = session.send(protocol.PlayEntityEvent, evPkt)
		}
		dim := world.NormalizeDimension(snap.Dimension)
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunkExcept(dim, cx, cz, session.Profile.UUID, protocol.PlayEntityEvent, evPkt)
		s.SendPlayerEquipmentPacket(session)
	}
	return broke
}

// EnchantmentAttackBonus returns the flat melee bonus damage added by weapon
// enchantments (Sharpness, Smite against undead, Bane of Arthropods against
// arthropods) against targetEntityType.
func EnchantmentAttackBonus(meta ItemMeta, targetEntityType string) float32 {
	var bonus float32
	if sharp := meta.EnchantmentLevel("minecraft:sharpness"); sharp > 0 {
		bonus += 0.5*float32(sharp) + 0.5
	}
	if smite := meta.EnchantmentLevel("minecraft:smite"); smite > 0 && isUndeadEntityType(targetEntityType) {
		bonus += 2.5 * float32(smite)
	}
	if bane := meta.EnchantmentLevel("minecraft:bane_of_arthropods"); bane > 0 && isArthropodEntityType(targetEntityType) {
		bonus += 2.5 * float32(bane)
	}
	return bonus
}

func isUndeadEntityType(entityType string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entityType)), "minecraft:")
	switch name {
	case "zombie", "zombie_villager", "husk", "drowned", "zombified_piglin", "zoglin",
		"skeleton", "stray", "wither_skeleton", "bogged", "wither", "phantom",
		"skeleton_horse", "zombie_horse", "zombie_nautilus":
		return true
	default:
		return false
	}
}

func isArthropodEntityType(entityType string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entityType)), "minecraft:")
	switch name {
	case "spider", "cave_spider", "silverfish", "endermite", "bee":
		return true
	default:
		return false
	}
}

// EnchantmentKnockbackBonus returns the Knockback level on meta.
func EnchantmentKnockbackBonus(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:knockback")
}

// EnchantmentKnockbackLevel returns the Knockback level on meta.
func EnchantmentKnockbackLevel(meta ItemMeta) int {
	return EnchantmentKnockbackBonus(meta)
}

// EnchantmentFireAspectSeconds returns the burn duration in seconds inflicted
// by Fire Aspect on meta (4 seconds per level).
func EnchantmentFireAspectSeconds(meta ItemMeta) int {
	lvl := meta.EnchantmentLevel("minecraft:fire_aspect")
	if lvl <= 0 {
		return 0
	}
	return lvl * 4
}

// EnchantmentFireAspectTicks returns the burn duration in ticks inflicted by
// Fire Aspect on meta (80 ticks / 4 seconds per level).
func EnchantmentFireAspectTicks(meta ItemMeta) int {
	return EnchantmentFireAspectSeconds(meta) * 20
}

// EnchantmentLootingLevel returns the Looting level on meta.
func EnchantmentLootingLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:looting")
}

// EnchantmentBaneOfArthropodsLevel returns the Bane of Arthropods level on meta.
func EnchantmentBaneOfArthropodsLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:bane_of_arthropods")
}

// EnchantmentDensityLevel returns the Density level on meta.
func EnchantmentDensityLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:density")
}

// EnchantmentBreachLevel returns the Breach level on meta.
func EnchantmentBreachLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:breach")
}

// EnchantmentWindBurstLevel returns the Wind Burst level on meta.
func EnchantmentWindBurstLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:wind_burst")
}

// EnchantmentArmorProtection computes the fractional damage reduction in [0, 0.80]
// granted by equipped armor pieces against damageType, matching vanilla
// EnchantmentProtectionFactor (4% per EPF point, capped at 20 EPF = 80%).
func EnchantmentArmorProtection(armorMetas []ItemMeta, damageType string) float32 {
	dt := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(damageType)), "minecraft:")
	if dt == "out_of_world" || dt == "generic_kill" || dt == "starve" {
		return 0
	}

	isFire := dt == "in_fire" || dt == "on_fire" || dt == "lava" || dt == "hot_floor" || dt == "fireball" || dt == "unattributed_fireball"
	isFall := dt == "fall" || dt == "stalagmite"
	isBlast := dt == "explosion" || dt == "player_explosion" || dt == "fireworks"
	isProj := dt == "arrow" || dt == "trident" || dt == "mob_projectile" || dt == "spit" || dt == "thrown" || dt == "fireball" || dt == "wither_skull" || dt == "wind_charge"

	epf := 0
	for _, m := range armorMetas {
		if p := m.EnchantmentLevel("minecraft:protection"); p > 0 {
			epf += p
		}
		if isFire {
			if fp := m.EnchantmentLevel("minecraft:fire_protection"); fp > 0 {
				epf += fp * 2
			}
		}
		if isFall {
			if ff := m.EnchantmentLevel("minecraft:feather_falling"); ff > 0 {
				epf += ff * 3
			}
		}
		if isBlast {
			if bp := m.EnchantmentLevel("minecraft:blast_protection"); bp > 0 {
				epf += bp * 2
			}
		}
		if isProj {
			if pp := m.EnchantmentLevel("minecraft:projectile_protection"); pp > 0 {
				epf += pp * 2
			}
		}
	}
	if epf > 20 {
		epf = 20
	}
	return float32(epf) * 0.04
}

// EnchantmentMiningSpeedBonus returns the additive mining speed bonus from
// Efficiency (level^2 + 1 when level > 0, or 0 otherwise).
func EnchantmentMiningSpeedBonus(meta ItemMeta) float32 {
	lvl := meta.EnchantmentLevel("minecraft:efficiency")
	if lvl <= 0 {
		return 0
	}
	return float32(lvl*lvl + 1)
}

// HasSilkTouch reports whether meta has the Silk Touch enchantment.
func HasSilkTouch(meta ItemMeta) bool {
	return meta.EnchantmentLevel("minecraft:silk_touch") > 0
}

// EnchantmentFortuneLevel returns the Fortune level on meta.
func EnchantmentFortuneLevel(meta ItemMeta) int {
	return meta.EnchantmentLevel("minecraft:fortune")
}

// ApplyBlockDropEnchantments computes the item stack dropped when breaking
// blockState with a tool carrying toolMeta (handling Silk Touch and Fortune).
func ApplyBlockDropEnchantments(blockState uint16, toolMeta ItemMeta, rng *rand.Rand) (world.ItemStack, bool) {
	blockName := world.BlockName(blockState)
	if blockName == "" {
		return world.ItemStack{}, false
	}

	if HasSilkTouch(toolMeta) && isSilkTouchEligibleBlock(blockName) {
		st := world.NewNamedItemStack(blockName, 1)
		if !st.IsEmpty() && st.ResolvedItemID() > 0 {
			return st, true
		}
	}

	baseDrop, ok := world.BlockDropItem(blockState)
	if !ok {
		return world.ItemStack{}, false
	}

	fortune := EnchantmentFortuneLevel(toolMeta)
	if fortune > 0 && isFortuneOreBlock(blockName) {
		mult := int32(1)
		if rng != nil {
			// Vanilla ore drops: roll in [0, fortune+1]; values > 0 multiply by (roll + 1).
			r := rng.Intn(fortune + 2)
			if r > 0 {
				mult = int32(r + 1)
			}
		} else {
			mult = int32(fortune + 1)
		}
		count := baseDrop.Count * mult
		if count > MaxItemStackSize {
			count = MaxItemStackSize
		}
		return world.NewItemStack(baseDrop.ResolvedItemID(), count), true
	}

	return baseDrop, true
}

func isSilkTouchEligibleBlock(blockName string) bool {
	switch blockName {
	case "minecraft:stone", "minecraft:grass_block", "minecraft:Glass", "minecraft:glass",
		"minecraft:coal_ore", "minecraft:deepslate_coal_ore",
		"minecraft:iron_ore", "minecraft:deepslate_iron_ore",
		"minecraft:copper_ore", "minecraft:deepslate_copper_ore",
		"minecraft:gold_ore", "minecraft:deepslate_gold_ore",
		"minecraft:redstone_ore", "minecraft:deepslate_redstone_ore",
		"minecraft:emerald_ore", "minecraft:deepslate_emerald_ore",
		"minecraft:lapis_ore", "minecraft:deepslate_lapis_ore",
		"minecraft:diamond_ore", "minecraft:deepslate_diamond_ore",
		"minecraft:nether_gold_ore", "minecraft:nether_quartz_ore",
		"minecraft:bookshelf", "minecraft:ender_chest", "minecraft:glowstone",
		"minecraft:sea_lantern", "minecraft:ice", "minecraft:packed_ice", "minecraft:blue_ice":
		return true
	default:
		return strings.HasSuffix(blockName, "_ore") || strings.HasSuffix(blockName, "_glass")
	}
}

func isFortuneOreBlock(blockName string) bool {
	switch blockName {
	case "minecraft:coal_ore", "minecraft:deepslate_coal_ore",
		"minecraft:diamond_ore", "minecraft:deepslate_diamond_ore",
		"minecraft:emerald_ore", "minecraft:deepslate_emerald_ore",
		"minecraft:lapis_ore", "minecraft:deepslate_lapis_ore",
		"minecraft:redstone_ore", "minecraft:deepslate_redstone_ore",
		"minecraft:copper_ore", "minecraft:deepslate_copper_ore",
		"minecraft:iron_ore", "minecraft:deepslate_iron_ore",
		"minecraft:gold_ore", "minecraft:deepslate_gold_ore",
		"minecraft:nether_gold_ore", "minecraft:nether_quartz_ore",
		"minecraft:amethyst_cluster":
		return true
	default:
		return strings.HasSuffix(blockName, "_ore")
	}
}
