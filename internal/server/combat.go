package server

import (
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Protocol 775 (26.1.2) packet IDs and constants for combat, animations, and sounds.
const (
	// PlayAttackSB is ServerboundAttackPacket (0x01 in protocol 775).
	PlayAttackSB int32 = 0x01
	// PlayInteractSB is ServerboundInteractPacket (0x1a in protocol 775).
	PlayInteractSB int32 = 0x1a
	// PlaySwingSB is ServerboundSwingPacket (0x3f in protocol 775).
	PlaySwingSB int32 = 0x3f

	// PlayAnimateCB is ClientboundAnimatePacket (0x02 in protocol 775).
	PlayAnimateCB int32 = 0x02
	// PlaySoundEntityPacketID is ClientboundSoundEntityPacket (0x74 in protocol 775).
	PlaySoundEntityPacketID int32 = 0x74
	// PlaySoundPacketID is ClientboundSoundPacket (0x75 in protocol 775).
	PlaySoundPacketID int32 = 0x75

	// Interact packet action types.
	InteractActionInteract   int32 = 0
	InteractActionAttack     int32 = 1
	InteractActionInteractAt int32 = 2

	// ClientboundEntityEventPacket (0x22) event IDs.
	EntityEventKineticHit byte = 2
	EntityEventDeath      byte = 3
	EntityEventPoof       byte = 60

	// ClientboundAnimatePacket (0x02) action IDs.
	AnimateSwingMainHand    byte = 0
	AnimateWakeUp           byte = 2
	AnimateSwingOffHand     byte = 3
	AnimateCriticalHit      byte = 4
	AnimateMagicCriticalHit byte = 5

	// SoundSource enum indices matching net.minecraft.sounds.SoundSource.
	SoundSourceMaster  int32 = 0
	SoundSourceMusic   int32 = 1
	SoundSourceRecords int32 = 2
	SoundSourceWeather int32 = 3
	SoundSourceBlocks  int32 = 4
	SoundSourceHostile int32 = 5
	SoundSourceNeutral int32 = 6
	SoundSourcePlayers int32 = 7
	SoundSourceAmbient int32 = 8
	SoundSourceVoice   int32 = 9
	SoundSourceUI      int32 = 10

	// Player inventory container armor slots (containerId 0).
	ArmorSlotHead  int = 5
	ArmorSlotChest int = 6
	ArmorSlotLegs  int = 7
	ArmorSlotFeet  int = 8

	// Vanilla 26.1.2 combat parameters.
	BasePlayerAttackDamage        float32 = 1.0
	BasePlayerAttackSpeed         float32 = 4.0
	MaxMeleeAttackReach           float64 = 6.0
	BaseKnockbackStrength         float64 = 0.4
	SprintKnockbackBonus          float64 = 0.4
	KnockbackEnchantBonusPerLevel float64 = 0.5
	KnockbackVerticalImpulse      float64 = 0.36
	CriticalHitMultiplier         float32 = 1.5
	MaceSmashMinFallDistance      float64 = 1.5
	MaceSmashHeavyFallDistance    float64 = 5.0
	MaceSmashKnockbackRadius      float64 = 3.5
	BreachArmorReductionPerLevel  float32 = 0.15

	// Default Mob Max Health values (vanilla 26.1.2).
	DefaultZombieMaxHealth float32 = 20.0
	DefaultPigMaxHealth    float32 = 10.0
	DefaultMobMaxHealth    float32 = 20.0
)

// WeaponStats holds the total attack damage and attack speed when an item is
// held in the main hand.
type WeaponStats struct {
	AttackDamage float32
	AttackSpeed  float32
}

// vanillaWeapons maps canonical weapon and tool identifiers to their vanilla
// 26.1.2 main-hand total attack damage (1.0 base + material bonus + tool bonus)
// and total attack speed (4.0 base + modifier).
var vanillaWeapons = map[string]WeaponStats{
	// Swords (speed = 4.0 - 2.4 = 1.6)
	"minecraft:wooden_sword":    {AttackDamage: 4.0, AttackSpeed: 1.6},
	"minecraft:golden_sword":    {AttackDamage: 4.0, AttackSpeed: 1.6},
	"minecraft:stone_sword":     {AttackDamage: 5.0, AttackSpeed: 1.6},
	"minecraft:copper_sword":    {AttackDamage: 5.0, AttackSpeed: 1.6},
	"minecraft:iron_sword":      {AttackDamage: 6.0, AttackSpeed: 1.6},
	"minecraft:diamond_sword":   {AttackDamage: 7.0, AttackSpeed: 1.6},
	"minecraft:netherite_sword": {AttackDamage: 8.0, AttackSpeed: 1.6},

	// Axes
	"minecraft:wooden_axe":    {AttackDamage: 7.0, AttackSpeed: 0.8},
	"minecraft:golden_axe":    {AttackDamage: 7.0, AttackSpeed: 1.0},
	"minecraft:stone_axe":     {AttackDamage: 9.0, AttackSpeed: 0.8},
	"minecraft:copper_axe":    {AttackDamage: 9.0, AttackSpeed: 0.8},
	"minecraft:iron_axe":      {AttackDamage: 9.0, AttackSpeed: 0.9},
	"minecraft:diamond_axe":   {AttackDamage: 9.0, AttackSpeed: 1.0},
	"minecraft:netherite_axe": {AttackDamage: 10.0, AttackSpeed: 1.0},

	// Pickaxes (speed = 4.0 - 2.8 = 1.2)
	"minecraft:wooden_pickaxe":    {AttackDamage: 2.0, AttackSpeed: 1.2},
	"minecraft:golden_pickaxe":    {AttackDamage: 2.0, AttackSpeed: 1.2},
	"minecraft:stone_pickaxe":     {AttackDamage: 3.0, AttackSpeed: 1.2},
	"minecraft:copper_pickaxe":    {AttackDamage: 3.0, AttackSpeed: 1.2},
	"minecraft:iron_pickaxe":      {AttackDamage: 4.0, AttackSpeed: 1.2},
	"minecraft:diamond_pickaxe":   {AttackDamage: 5.0, AttackSpeed: 1.2},
	"minecraft:netherite_pickaxe": {AttackDamage: 6.0, AttackSpeed: 1.2},

	// Shovels (speed = 4.0 - 3.0 = 1.0)
	"minecraft:wooden_shovel":    {AttackDamage: 2.5, AttackSpeed: 1.0},
	"minecraft:golden_shovel":    {AttackDamage: 2.5, AttackSpeed: 1.0},
	"minecraft:stone_shovel":     {AttackDamage: 3.5, AttackSpeed: 1.0},
	"minecraft:copper_shovel":    {AttackDamage: 3.5, AttackSpeed: 1.0},
	"minecraft:iron_shovel":      {AttackDamage: 4.5, AttackSpeed: 1.0},
	"minecraft:diamond_shovel":   {AttackDamage: 5.5, AttackSpeed: 1.0},
	"minecraft:netherite_shovel": {AttackDamage: 6.5, AttackSpeed: 1.0},

	// Hoes
	"minecraft:wooden_hoe":    {AttackDamage: 1.0, AttackSpeed: 1.0},
	"minecraft:golden_hoe":    {AttackDamage: 1.0, AttackSpeed: 1.0},
	"minecraft:stone_hoe":     {AttackDamage: 1.0, AttackSpeed: 2.0},
	"minecraft:copper_hoe":    {AttackDamage: 1.0, AttackSpeed: 2.0},
	"minecraft:iron_hoe":      {AttackDamage: 1.0, AttackSpeed: 3.0},
	"minecraft:diamond_hoe":   {AttackDamage: 1.0, AttackSpeed: 4.0},
	"minecraft:netherite_hoe": {AttackDamage: 1.0, AttackSpeed: 4.0},

	// Trident & Mace
	"minecraft:trident": {AttackDamage: 9.0, AttackSpeed: 1.1},
	"minecraft:mace":    {AttackDamage: 6.0, AttackSpeed: 0.6},
}

// ArmorStats holds the defense points, armor toughness, and equipment slot for
// a wearable armor item.
type ArmorStats struct {
	Defense   float32
	Toughness float32
	Slot      int
}

// vanillaArmor maps canonical armor item identifiers to their vanilla 26.1.2
// ArmorMaterials defense, toughness, and container slot.
var vanillaArmor = map[string]ArmorStats{
	// Leather
	"minecraft:leather_helmet":     {Defense: 1, Toughness: 0, Slot: ArmorSlotHead},
	"minecraft:leather_chestplate": {Defense: 3, Toughness: 0, Slot: ArmorSlotChest},
	"minecraft:leather_leggings":   {Defense: 2, Toughness: 0, Slot: ArmorSlotLegs},
	"minecraft:leather_boots":      {Defense: 1, Toughness: 0, Slot: ArmorSlotFeet},

	// Copper (26.1.2)
	"minecraft:copper_helmet":     {Defense: 2, Toughness: 0, Slot: ArmorSlotHead},
	"minecraft:copper_chestplate": {Defense: 4, Toughness: 0, Slot: ArmorSlotChest},
	"minecraft:copper_leggings":   {Defense: 3, Toughness: 0, Slot: ArmorSlotLegs},
	"minecraft:copper_boots":      {Defense: 1, Toughness: 0, Slot: ArmorSlotFeet},

	// Chainmail
	"minecraft:chainmail_helmet":     {Defense: 2, Toughness: 0, Slot: ArmorSlotHead},
	"minecraft:chainmail_chestplate": {Defense: 5, Toughness: 0, Slot: ArmorSlotChest},
	"minecraft:chainmail_leggings":   {Defense: 4, Toughness: 0, Slot: ArmorSlotLegs},
	"minecraft:chainmail_boots":      {Defense: 1, Toughness: 0, Slot: ArmorSlotFeet},

	// Iron
	"minecraft:iron_helmet":     {Defense: 2, Toughness: 0, Slot: ArmorSlotHead},
	"minecraft:iron_chestplate": {Defense: 6, Toughness: 0, Slot: ArmorSlotChest},
	"minecraft:iron_leggings":   {Defense: 5, Toughness: 0, Slot: ArmorSlotLegs},
	"minecraft:iron_boots":      {Defense: 2, Toughness: 0, Slot: ArmorSlotFeet},

	// Golden
	"minecraft:golden_helmet":     {Defense: 2, Toughness: 0, Slot: ArmorSlotHead},
	"minecraft:golden_chestplate": {Defense: 5, Toughness: 0, Slot: ArmorSlotChest},
	"minecraft:golden_leggings":   {Defense: 3, Toughness: 0, Slot: ArmorSlotLegs},
	"minecraft:golden_boots":      {Defense: 1, Toughness: 0, Slot: ArmorSlotFeet},

	// Diamond
	"minecraft:diamond_helmet":     {Defense: 3, Toughness: 2, Slot: ArmorSlotHead},
	"minecraft:diamond_chestplate": {Defense: 8, Toughness: 2, Slot: ArmorSlotChest},
	"minecraft:diamond_leggings":   {Defense: 6, Toughness: 2, Slot: ArmorSlotLegs},
	"minecraft:diamond_boots":      {Defense: 3, Toughness: 2, Slot: ArmorSlotFeet},

	// Netherite
	"minecraft:netherite_helmet":     {Defense: 3, Toughness: 3, Slot: ArmorSlotHead},
	"minecraft:netherite_chestplate": {Defense: 8, Toughness: 3, Slot: ArmorSlotChest},
	"minecraft:netherite_leggings":   {Defense: 6, Toughness: 3, Slot: ArmorSlotLegs},
	"minecraft:netherite_boots":      {Defense: 3, Toughness: 3, Slot: ArmorSlotFeet},

	// Turtle Helmet
	"minecraft:turtle_helmet": {Defense: 2, Toughness: 0, Slot: ArmorSlotHead},
}

// IsSwordItem reports whether itemName is one of the 7 vanilla 26.1.2 swords
// eligible for sweep attacks (`#minecraft:swords`).
func IsSwordItem(itemName string) bool {
	switch normalizeFoodItemID(itemName) {
	case "minecraft:wooden_sword",
		"minecraft:golden_sword",
		"minecraft:stone_sword",
		"minecraft:copper_sword",
		"minecraft:iron_sword",
		"minecraft:diamond_sword",
		"minecraft:netherite_sword":
		return true
	default:
		return false
	}
}

// IsMaceItem reports whether itemName is minecraft:mace.
func IsMaceItem(itemName string) bool {
	return normalizeFoodItemID(itemName) == "minecraft:mace"
}

// MaceSmashBonusDamage returns the vanilla 26.1.2 Mace smash attack bonus
// damage for a falling hit (fallDistance > 1.5 blocks):
//
//	4 * min(d, 3) + 2 * min(max(d-3, 0), 5) + max(d-8, 0) + 0.5 * densityLevel * d
func MaceSmashBonusDamage(fallDistance float64, densityLevel int) float32 {
	if fallDistance <= MaceSmashMinFallDistance {
		return 0
	}
	d := fallDistance
	first3 := math.Min(d, 3.0)
	next5 := math.Min(math.Max(d-3.0, 0.0), 5.0)
	beyond8 := math.Max(d-8.0, 0.0)
	bonus := 4.0*first3 + 2.0*next5 + beyond8
	if densityLevel > 0 {
		bonus += 0.5 * float64(densityLevel) * d
	}
	return float32(bonus)
}

// WindBurstKnockupVelocity returns the upward velocity impulse applied to the
// attacker when landing a Mace smash hit enchanted with Wind Burst (levels 1..3).
func WindBurstKnockupVelocity(windBurstLevel int) float64 {
	if windBurstLevel <= 0 {
		return 0
	}
	switch windBurstLevel {
	case 1:
		return 0.95
	case 2:
		return 1.35
	default:
		return 1.35 + 0.4*float64(windBurstLevel-2)
	}
}

// SweepingDamageRatio returns the vanilla Sweeping Edge damage ratio:
// level / (level + 1) for level > 0, or 0 for level <= 0.
func SweepingDamageRatio(level int32) float32 {
	if level <= 0 {
		return 0
	}
	return float32(level) / float32(level+1)
}

// ItemAttackStats returns the total main-hand attack damage and attack speed for
// itemName (defaults to 1.0 damage and 4.0 attack speed for unarmed/non-weapons).
func ItemAttackStats(itemName string) (damage, attackSpeed float32) {
	if stats, ok := vanillaWeapons[normalizeFoodItemID(itemName)]; ok {
		return stats.AttackDamage, stats.AttackSpeed
	}
	return BasePlayerAttackDamage, BasePlayerAttackSpeed
}

// StackAttackStats returns the total main-hand attack damage and attack speed for stack.
func StackAttackStats(stack world.ItemStack) (damage, attackSpeed float32) {
	if stack.IsEmpty() {
		return BasePlayerAttackDamage, BasePlayerAttackSpeed
	}
	return ItemAttackStats(stack.ResolvedID())
}

// PlayerAttackDamageAndSpeed returns the base melee attack damage and attack
// speed for session's currently held item.
func PlayerAttackDamageAndSpeed(session *PlayerSession) (damage, attackSpeed float32) {
	if session == nil {
		return BasePlayerAttackDamage, BasePlayerAttackSpeed
	}
	return StackAttackStats(session.HeldItem())
}

// ArmorItemStats returns the defense, toughness, and armor slot for itemName,
// or false if the item is not wearable armor.
func ArmorItemStats(itemName string) (ArmorStats, bool) {
	stats, ok := vanillaArmor[normalizeFoodItemID(itemName)]
	return stats, ok
}

// ArmorDefense returns the total armor defense points (clamped to [0, 20]) and
// total armor toughness worn by session in container slots 5..8.
func (session *PlayerSession) ArmorDefense() (defense, toughness float32) {
	if session == nil {
		return 0, 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	for slot := ArmorSlotHead; slot <= ArmorSlotFeet; slot++ {
		stack := session.inventory[slot]
		if stack.IsEmpty() {
			continue
		}
		if stats, ok := ArmorItemStats(stack.ResolvedID()); ok {
			defense += stats.Defense
			toughness += stats.Toughness
		}
	}
	if defense > 20.0 {
		defense = 20.0
	}
	return defense, toughness
}

// DamageAfterArmor implements net.minecraft.world.damagesource.CombatRules.getDamageAfterAbsorb:
//
//	f = 2.0 + armorToughness / 4.0
//	g = clamp(armorDefense - damage / f, armorDefense * 0.2, 20.0)
//	return damage * (1.0 - g / 25.0)
func DamageAfterArmor(damage, armorDefense, armorToughness float32) float32 {
	return DamageAfterArmorWithBreach(damage, armorDefense, armorToughness, 0)
}

// DamageAfterArmorWithBreach implements CombatRules.getDamageAfterAbsorb with
// vanilla 26.1.2 Breach enchantment armor penetration (-15% effective armor
// reduction per Breach level, clamped to >= 0).
func DamageAfterArmorWithBreach(damage, armorDefense, armorToughness float32, breachLevel int) float32 {
	if damage <= 0 {
		return 0
	}
	if armorDefense <= 0 {
		return damage
	}
	if armorDefense > 20.0 {
		armorDefense = 20.0
	}
	if armorToughness < 0 {
		armorToughness = 0
	}
	f := float32(2.0) + armorToughness/4.0
	g := armorDefense - damage/f
	minG := armorDefense * 0.2
	if g < minG {
		g = minG
	}
	if g > 20.0 {
		g = 20.0
	}
	armorFrac := g / 25.0
	if breachLevel > 0 {
		armorFrac -= BreachArmorReductionPerLevel * float32(breachLevel)
		if armorFrac < 0 {
			armorFrac = 0
		}
	}
	return damage * (1.0 - armorFrac)
}

// ScaleDamageByDifficulty scales incoming mob/environment damage according to
// vanilla difficulty rules.
func ScaleDamageByDifficulty(damage float32, diff Difficulty) float32 {
	switch diff {
	case DifficultyPeaceful:
		return 0
	case DifficultyEasy:
		scaled := damage*0.5 + 1.0
		if scaled < damage {
			return scaled
		}
		return damage
	case DifficultyHard:
		return damage * 1.5
	default:
		return damage
	}
}

// KnockbackResistance returns the total knockback resistance in [0.0, 1.0]
// granted by worn Netherite armor in container slots 5..8 (0.1 per piece).
func (session *PlayerSession) KnockbackResistance() float64 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	var kbRes float64
	for slot := ArmorSlotHead; slot <= ArmorSlotFeet; slot++ {
		stack := session.inventory[slot]
		if stack.IsEmpty() {
			continue
		}
		switch normalizeFoodItemID(stack.ResolvedID()) {
		case "minecraft:netherite_helmet",
			"minecraft:netherite_chestplate",
			"minecraft:netherite_leggings",
			"minecraft:netherite_boots":
			kbRes += 0.1
		}
	}
	if kbRes > 1.0 {
		kbRes = 1.0
	}
	return kbRes
}

// PlayerKnockbackResistance returns session's effective knockback resistance in
// [0.0, 1.0], combining worn Netherite armor (0.1 per piece) with any
// minecraft:knockback_resistance attribute modifiers on the player.
func (s *Server) PlayerKnockbackResistance(session *PlayerSession) float64 {
	if session == nil {
		return 0
	}
	res := session.KnockbackResistance()
	if s != nil {
		if attrTotal, err := s.GetTargetAttributeTotal(session, 0, "minecraft:knockback_resistance"); err == nil && attrTotal > 0 {
			res += attrTotal
		}
	}
	if res < 0 {
		return 0
	}
	if res > 1.0 {
		return 1.0
	}
	return res
}

type playerCombatState struct {
	mu                   sync.Mutex
	attackStrengthTicker int
	lastSelectedSlot     int32
	shieldBlocking       bool
	invulnerableTicks    int
	lastHurtDamage       float32
}

var playerCombatStates sync.Map // map[*PlayerSession]*playerCombatState

func getCombatState(session *PlayerSession) *playerCombatState {
	if session == nil {
		return nil
	}
	if v, ok := playerCombatStates.Load(session); ok {
		return v.(*playerCombatState)
	}
	sel := session.SelectedSlot()
	initState := &playerCombatState{
		attackStrengthTicker: 100, // Start fully charged before the first swing
		lastSelectedSlot:     sel,
	}
	actual, _ := playerCombatStates.LoadOrStore(session, initState)
	return actual.(*playerCombatState)
}

// SetBlockingWithShield sets whether session is actively raising a shield to block attacks/projectiles.
func (session *PlayerSession) SetBlockingWithShield(blocking bool) {
	if session == nil {
		return
	}
	st := getCombatState(session)
	st.mu.Lock()
	st.shieldBlocking = blocking
	st.mu.Unlock()
}

// IsBlockingWithShield reports whether session has a shield raised (or is
// actively blocking while holding a minecraft:shield in main hand or offhand).
func (session *PlayerSession) IsBlockingWithShield() bool {
	if session == nil || session.IsDead() {
		return false
	}
	st := getCombatState(session)
	st.mu.Lock()
	blocking := st.shieldBlocking
	st.mu.Unlock()
	if !blocking {
		return false
	}
	mainItem := session.HeldItem()
	if !mainItem.IsEmpty() && normalizeFoodItemID(mainItem.ResolvedID()) == "minecraft:shield" {
		return true
	}
	offItem := session.InventorySlot(45)
	if !offItem.IsEmpty() && normalizeFoodItemID(offItem.ResolvedID()) == "minecraft:shield" {
		return true
	}
	return true
}

// UseShield starts blocking with a shield when session uses a minecraft:shield
// in hand (0 = main hand, 1 = offhand).
func (s *Server) UseShield(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() || s.IsPlayerShieldDisabled(session) || session.IsItemOnCooldown(ShieldItemID) {
		return false
	}
	_, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() || normalizeFoodItemID(stack.ResolvedID()) != "minecraft:shield" {
		return false
	}
	session.SetBlockingWithShield(true)
	return true
}

// DeflectProjectileWithShield handles a shield deflecting an incoming projectile
// for session, playing the shield block sound and firing TriggerDeflectedProjectile.
func (s *Server) DeflectProjectileWithShield(session *PlayerSession) bool {
	if s == nil || session == nil || !session.IsBlockingWithShield() || s.IsPlayerShieldDisabled(session) || session.IsItemOnCooldown(ShieldItemID) {
		return false
	}
	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(snap.EntityID, EntityEventShieldBlock))
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.shield.block", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	s.TriggerDeflectedProjectile(session)
	return true
}

func isProjectileDamageCause(cause string) bool {
	switch normalizeFoodItemID(cause) {
	case "minecraft:arrow", "minecraft:skeleton", "minecraft:trident",
		"minecraft:mob_projectile", "minecraft:projectile", "minecraft:spit",
		"minecraft:fireball", "minecraft:wind_charge", "minecraft:wither_skull":
		return true
	default:
		return false
	}
}

// AttackCooldownDelayTicks returns the number of ticks required for a full-strength
// swing at attackSpeed: 20.0 / attackSpeed.
func AttackCooldownDelayTicks(attackSpeed float32) float32 {
	if attackSpeed <= 0 {
		attackSpeed = BasePlayerAttackSpeed
	}
	return 20.0 / attackSpeed
}

// AttackStrengthScale implements Player.getAttackStrengthScale(adjustTicks):
// clamp((ticksSinceLastAttack + adjustTicks) / (20.0 / attackSpeed), 0.0, 1.0).
func AttackStrengthScale(ticksSinceLastAttack int, attackSpeed, adjustTicks float32) float32 {
	delay := AttackCooldownDelayTicks(attackSpeed)
	if delay <= 0 {
		return 1.0
	}
	scale := (float32(ticksSinceLastAttack) + adjustTicks) / delay
	if scale < 0 {
		return 0
	}
	if scale > 1 {
		return 1
	}
	return scale
}

// AttackDamageMultiplier implements Player.baseDamageScaleFactor:
// 0.2 + scale * scale * 0.8.
func AttackDamageMultiplier(scale float32) float32 {
	if scale < 0 {
		scale = 0
	}
	if scale > 1 {
		scale = 1
	}
	return 0.2 + scale*scale*0.8
}

// AttackStrengthTicks returns the number of ticks elapsed since session's last
// attack or hotbar slot switch.
func (session *PlayerSession) AttackStrengthTicks() int {
	if session == nil {
		return 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.attackStrengthTicker
}

// SetAttackStrengthTicks sets session's attack cooldown tick counter.
func (session *PlayerSession) SetAttackStrengthTicks(ticks int) {
	if session == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	st.attackStrengthTicker = ticks
	st.lastSelectedSlot = session.SelectedSlot()
	st.mu.Unlock()
}

// ResetAttackCooldown resets session's attack strength ticker to 0.
func (session *PlayerSession) ResetAttackCooldown() {
	session.SetAttackStrengthTicks(0)
}

// CurrentAttackStrengthScale returns session's current attack strength scale in
// [0.0, 1.0] for the currently held item.
func (session *PlayerSession) CurrentAttackStrengthScale(adjustTicks float32) float32 {
	if session == nil {
		return 1.0
	}
	_, speed := PlayerAttackDamageAndSpeed(session)
	sel := session.SelectedSlot()
	st := getCombatState(session)
	st.mu.Lock()
	if st.lastSelectedSlot != sel {
		st.lastSelectedSlot = sel
		st.attackStrengthTicker = 0
	}
	ticks := st.attackStrengthTicker
	st.mu.Unlock()
	return AttackStrengthScale(ticks, speed, adjustTicks)
}

func (s *Server) tickPlayerCombatCooldown(session *PlayerSession) {
	if session == nil {
		return
	}
	sel := session.SelectedSlot()
	st := getCombatState(session)
	st.mu.Lock()
	if st.lastSelectedSlot != sel {
		st.lastSelectedSlot = sel
		st.attackStrengthTicker = 0
	} else if st.attackStrengthTicker < 10000 {
		st.attackStrengthTicker++
	}
	if st.invulnerableTicks > 0 {
		st.invulnerableTicks--
		if st.invulnerableTicks <= 0 {
			st.invulnerableTicks = 0
			st.lastHurtDamage = 0
		}
	}
	st.mu.Unlock()
}

// DefaultInvulnerableTicks is the vanilla 26.1.2 LivingEntity.invulnerableTime
// duration (20 ticks, with a 10-tick damage-immunity half-period).
const (
	DefaultInvulnerableTicks    = 20
	InvulnerableHalfPeriodTicks = 10
)

// InvulnerableTicks returns session's remaining damage invulnerability ticks (0..20).
func (session *PlayerSession) InvulnerableTicks() int {
	if session == nil {
		return 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.invulnerableTicks
}

// SetInvulnerableTicks sets session's remaining damage invulnerability ticks.
func (session *PlayerSession) SetInvulnerableTicks(ticks int) {
	if session == nil {
		return
	}
	if ticks < 0 {
		ticks = 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	st.invulnerableTicks = ticks
	if ticks == 0 {
		st.lastHurtDamage = 0
	}
	st.mu.Unlock()
}

// LastHurtDamage returns the raw damage amount recorded on session's most recent
// hit during its current invulnerability window.
func (session *PlayerSession) LastHurtDamage() float32 {
	if session == nil {
		return 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastHurtDamage
}

// SetLastHurtDamage sets the raw damage amount recorded for session's current
// invulnerability window.
func (session *PlayerSession) SetLastHurtDamage(dmg float32) {
	if session == nil {
		return
	}
	if dmg < 0 {
		dmg = 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	st.lastHurtDamage = dmg
	st.mu.Unlock()
}

// EvaluateInvulnerabilityDamage implements vanilla 26.1.2 LivingEntity.hurtServer
// invulnerability window logic (invulnerableTime = 20, half-period = 10):
//   - Bypasses invulnerability for out_of_world / generic_kill / kill.
//   - When invulnerableTicks > 10: rejects hits with rawDamage <= lastHurt;
//     for stronger hits (rawDamage > lastHurt), deals only (rawDamage - lastHurt)
//     and updates lastHurt to rawDamage.
//   - When invulnerableTicks <= 10: deals full rawDamage and starts a new
//     20-tick window with lastHurt = rawDamage.
func EvaluateInvulnerabilityDamage(rawDamage float32, cause string, invulnerableTicks int, lastHurt float32) (effectiveRaw float32, newInvulnerableTicks int, newLastHurt float32, allowed bool) {
	if rawDamage <= 0 {
		return 0, invulnerableTicks, lastHurt, false
	}
	switch cause {
	case "out_of_world", "generic_kill", "kill":
		return rawDamage, invulnerableTicks, lastHurt, true
	}
	if invulnerableTicks > InvulnerableHalfPeriodTicks {
		if rawDamage <= lastHurt {
			return 0, invulnerableTicks, lastHurt, false
		}
		return rawDamage - lastHurt, invulnerableTicks, rawDamage, true
	}
	return rawDamage, DefaultInvulnerableTicks, rawDamage, true
}

// DamagePlayerWithInvulnerability applies rawDamage to session while enforcing
// the 20-tick invulnerability period (and lastHurt difference upgrade) before
// delegating to DamagePlayerWithArmor.
func (s *Server) DamagePlayerWithInvulnerability(session *PlayerSession, rawDamage float32, cause string) float32 {
	if s == nil || session == nil || rawDamage <= 0 || session.IsDead() {
		return 0
	}
	st := getCombatState(session)
	st.mu.Lock()
	effRaw, nextTicks, nextLastHurt, ok := EvaluateInvulnerabilityDamage(rawDamage, cause, st.invulnerableTicks, st.lastHurtDamage)
	if !ok {
		st.mu.Unlock()
		return 0
	}
	st.invulnerableTicks = nextTicks
	st.lastHurtDamage = nextLastHurt
	st.mu.Unlock()
	if cause == "out_of_world" || cause == "generic_kill" || cause == "kill" {
		s.DamagePlayer(session, effRaw, cause)
		return effRaw
	}
	return s.DamagePlayerWithArmor(session, effRaw, cause)
}

// ApplyThornsRetaliation evaluates worn armor slots (5..8) on target for the
// minecraft:thorns enchantment (level L > 0: 0.15*L trigger chance per piece,
// 1..4 damage or L-10 when L > 10, plus 2 durability wear on the triggering
// armor piece) and applies the resulting thorns damage to attackerMobID or
// attackerPlayer.
func (s *Server) ApplyThornsRetaliation(target *PlayerSession, attackerMobID int32, attackerPlayer *PlayerSession, rng *rand.Rand) float32 {
	if s == nil || target == nil {
		return 0
	}
	r := rng
	if r == nil {
		r = rand.New(rand.NewSource(int64(target.EntityID)*31 + int64(attackerMobID)*17 + 1))
	}
	var totalThornsDamage float32
	for slot := ArmorSlotHead; slot <= ArmorSlotFeet; slot++ {
		stack := target.InventorySlot(slot)
		if stack.IsEmpty() {
			continue
		}
		meta := GetSlotItemMeta(target, slot)
		lvl := meta.EnchantmentLevel("minecraft:thorns")
		if lvl <= 0 {
			continue
		}
		chance := 0.15 * float64(lvl)
		if r.Float64() >= chance {
			continue
		}
		var dmg int32
		if lvl > 10 {
			dmg = int32(lvl - 10)
		} else {
			dmg = int32(1 + r.Intn(4))
		}
		if dmg > 0 {
			totalThornsDamage += float32(dmg)
		}
		s.DamagePlayerItemWithRand(target, slot, 2, r)
	}
	if totalThornsDamage <= 0 {
		return 0
	}
	snap := target.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:enchant.thorns.hit", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	if attackerMobID > 0 && s.entities != nil {
		if mob := s.entities.Get(attackerMobID); mob != nil {
			mobThornsDmg := totalThornsDamage
			if canonicalResourceName(mob.TypeName) == MobTypeWitch {
				mobThornsDmg = ComputeWitchDamageAfterMagicAbsorb2612(mob.ID, snap.EntityID, "thorns", mobThornsDmg)
			}
			s.applyDamageToMobBypassWolfArmor(mob, mobThornsDmg, target)
		}
	}
	if attackerPlayer != nil && !attackerPlayer.IsDead() {
		s.DamagePlayerWithEffects(attackerPlayer, totalThornsDamage, "thorns")
	}
	return totalThornsDamage
}

// ComputeKnockback computes the horizontal (vx, vz) and vertical (vy) knockback
// velocity impulse applied to a target at (targetX, targetZ) hit by an attacker
// at (attackerX, attackerZ) with facing yaw attackerYaw and knockback strength.
func ComputeKnockback(attackerX, attackerZ float64, attackerYaw float32, targetX, targetZ, strength float64) (vx, vy, vz float64) {
	if strength <= 0 {
		return 0, 0, 0
	}
	dx := targetX - attackerX
	dz := targetZ - attackerZ
	dist := math.Hypot(dx, dz)
	if dist < 1e-4 {
		rad := float64(attackerYaw) * (math.Pi / 180.0)
		dx = -math.Sin(rad)
		dz = math.Cos(rad)
		dist = 1.0
	}
	nx := dx / dist
	nz := dz / dist
	return nx * strength, KnockbackVerticalImpulse, nz * strength
}

type mobHurtEntry struct {
	hasHurt        bool
	lastHurtTick   int64
	lastHurtDamage float32
	explicitTicks  int
}

type serverMobHurtTracker struct {
	mu      sync.Mutex
	entries map[int32]*mobHurtEntry
}

type mobHurtRegistry struct {
	mu       sync.Mutex
	trackers map[*Server]*serverMobHurtTracker
}

var serverMobHurtRegistry mobHurtRegistry

func init() {
	registerServerCleanup(func(s *Server) {
		serverMobHurtRegistry.mu.Lock()
		delete(serverMobHurtRegistry.trackers, s)
		serverMobHurtRegistry.mu.Unlock()
	})
}

func (s *Server) mobHurtTracker() *serverMobHurtTracker {
	if s == nil {
		return nil
	}
	serverMobHurtRegistry.mu.Lock()
	defer serverMobHurtRegistry.mu.Unlock()
	if serverMobHurtRegistry.trackers == nil {
		serverMobHurtRegistry.trackers = make(map[*Server]*serverMobHurtTracker)
	}
	tr := serverMobHurtRegistry.trackers[s]
	if tr == nil {
		tr = &serverMobHurtTracker{
			entries: make(map[int32]*mobHurtEntry),
		}
		serverMobHurtRegistry.trackers[s] = tr
	}
	return tr
}

// MobInvulnerableTicks returns the remaining hurt invulnerability ticks
// (0..InvulnerableHalfPeriodTicks) for entityID based on the server's world clock.
func (s *Server) MobInvulnerableTicks(entityID int32) int {
	if s == nil || entityID <= 0 {
		return 0
	}
	tr := s.mobHurtTracker()
	gameTime, _ := s.WorldTime()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	entry := tr.entries[entityID]
	if entry == nil {
		return 0
	}
	if entry.explicitTicks > 0 {
		return entry.explicitTicks
	}
	if !entry.hasHurt || gameTime <= 0 {
		return 0
	}
	elapsed := gameTime - entry.lastHurtTick
	if elapsed < 0 || elapsed >= InvulnerableHalfPeriodTicks {
		return 0
	}
	return int(InvulnerableHalfPeriodTicks - elapsed)
}

// SetMobInvulnerableTicks sets an explicit hurt invulnerability window on entityID.
func (s *Server) SetMobInvulnerableTicks(entityID int32, ticks int, lastDamage float32) {
	if s == nil || entityID <= 0 {
		return
	}
	tr := s.mobHurtTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if ticks <= 0 {
		delete(tr.entries, entityID)
		return
	}
	if lastDamage < 0 {
		lastDamage = 0
	}
	gameTime, _ := s.WorldTime()
	tr.entries[entityID] = &mobHurtEntry{
		hasHurt:        true,
		lastHurtTick:   gameTime,
		lastHurtDamage: lastDamage,
		explicitTicks:  ticks,
	}
}

func (s *Server) clearMobHurtInvulnerability(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	tr := s.mobHurtTracker()
	tr.mu.Lock()
	delete(tr.entries, entityID)
	tr.mu.Unlock()
}

// evaluateMobHurtInvulnerability enforces vanilla 10-tick mob hurt i-frames
// (with higher-damage delta upgrade) whenever the world clock is active
// (gameTime > 0) or explicit mob i-frames were configured.
func (s *Server) evaluateMobHurtInvulnerability(entityID int32, rawDamage float32) (effectiveDamage float32, allowed bool) {
	if s == nil || entityID <= 0 || rawDamage <= 0 {
		return 0, false
	}
	gameTime, _ := s.WorldTime()
	tr := s.mobHurtTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()

	entry := tr.entries[entityID]
	if entry != nil && entry.explicitTicks > 0 {
		if rawDamage <= entry.lastHurtDamage {
			return 0, false
		}
		delta := rawDamage - entry.lastHurtDamage
		entry.lastHurtDamage = rawDamage
		return delta, true
	}
	if gameTime <= 0 {
		return rawDamage, true
	}
	if entry != nil && entry.hasHurt {
		elapsed := gameTime - entry.lastHurtTick
		if elapsed >= 0 && elapsed < InvulnerableHalfPeriodTicks {
			if rawDamage <= entry.lastHurtDamage {
				return 0, false
			}
			delta := rawDamage - entry.lastHurtDamage
			entry.lastHurtDamage = rawDamage
			return delta, true
		}
	}
	if entry == nil {
		entry = &mobHurtEntry{}
		tr.entries[entityID] = entry
	}
	entry.hasHurt = true
	entry.lastHurtTick = gameTime
	entry.lastHurtDamage = rawDamage
	entry.explicitTicks = 0
	return rawDamage, true
}
