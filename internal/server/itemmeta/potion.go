package itemmeta

import (
	"fmt"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// InfiniteEffectDuration represents an infinite status effect duration (-1 ticks).
const InfiniteEffectDuration int32 = -1

// MobEffectCategory classifies whether an effect is beneficial, harmful, or neutral.
const (
	EffectCategoryBeneficial = "beneficial"
	EffectCategoryHarmful    = "harmful"
	EffectCategoryNeutral    = "neutral"
)

// Canonical vanilla 26.1.2 mob effect identifiers.
const (
	EffectSpeed               = "minecraft:speed"
	EffectSlowness            = "minecraft:slowness"
	EffectHaste               = "minecraft:haste"
	EffectMiningFatigue       = "minecraft:mining_fatigue"
	EffectStrength            = "minecraft:strength"
	EffectInstantHealth       = "minecraft:instant_health"
	EffectInstantDamage       = "minecraft:instant_damage"
	EffectJumpBoost           = "minecraft:jump_boost"
	EffectNausea              = "minecraft:nausea"
	EffectRegeneration        = "minecraft:regeneration"
	EffectResistance          = "minecraft:resistance"
	EffectFireResistance      = "minecraft:fire_resistance"
	EffectWaterBreathing      = "minecraft:water_breathing"
	EffectInvisibility        = "minecraft:invisibility"
	EffectBlindness           = "minecraft:blindness"
	EffectNightVision         = "minecraft:night_vision"
	EffectHunger              = "minecraft:hunger"
	EffectWeakness            = "minecraft:weakness"
	EffectPoison              = "minecraft:poison"
	EffectWither              = "minecraft:wither"
	EffectHealthBoost         = "minecraft:health_boost"
	EffectAbsorption          = "minecraft:absorption"
	EffectSaturation          = "minecraft:saturation"
	EffectGlowing             = "minecraft:glowing"
	EffectLevitation          = "minecraft:levitation"
	EffectLuck                = "minecraft:luck"
	EffectUnluck              = "minecraft:unluck"
	EffectSlowFalling         = "minecraft:slow_falling"
	EffectConduitPower        = "minecraft:conduit_power"
	EffectDolphinsGrace       = "minecraft:dolphins_grace"
	EffectBadOmen             = "minecraft:bad_omen"
	EffectHeroOfTheVillage    = "minecraft:hero_of_the_village"
	EffectDarkness            = "minecraft:darkness"
	EffectTrialOmen           = "minecraft:trial_omen"
	EffectRaidOmen            = "minecraft:raid_omen"
	EffectWindCharged         = "minecraft:wind_charged"
	EffectWeaving             = "minecraft:weaving"
	EffectOozing              = "minecraft:oozing"
	EffectInfested            = "minecraft:infested"
	EffectBreathOfTheNautilus = "minecraft:breath_of_the_nautilus"
)

// DefaultPotionWaterColorRGB and DataComponentPotionContents match Minecraft 26.1.2 (protocol 775).
const (
	DefaultPotionWaterColorRGB  int32 = 0x385DC6
	DataComponentPotionContents int32 = 51
)

// MobEffectDef describes one vanilla 26.1.2 status effect in BuiltInRegistries.MOB_EFFECT.
type MobEffectDef struct {
	ID            string
	RegistryIndex int32
	Category      string
	Color         int32
	Instantaneous bool
}

// StatusEffectInstance represents one active or pending status effect with its
// amplifier (0 = level I), remaining duration in game ticks, and display flags.
type StatusEffectInstance struct {
	ID            string
	Amplifier     int32
	Duration      int32
	Ambient       bool
	ShowParticles bool
	ShowIcon      bool
}

// NewStatusEffectInstance constructs a standard visible status effect instance
// with particles and icon enabled.
func NewStatusEffectInstance(effectID string, duration, amplifier int32) StatusEffectInstance {
	if amplifier < 0 {
		amplifier = 0
	}
	return StatusEffectInstance{
		ID:            CanonicalEffectID(effectID),
		Amplifier:     amplifier,
		Duration:      duration,
		Ambient:       false,
		ShowParticles: true,
		ShowIcon:      true,
	}
}

// Clone returns a copy of inst with a canonicalized ID.
func (inst StatusEffectInstance) Clone() StatusEffectInstance {
	inst.ID = CanonicalEffectID(inst.ID)
	return inst
}

// IsInfinite reports whether the effect has an infinite duration (-1).
func (inst StatusEffectInstance) IsInfinite() bool {
	return inst.Duration == InfiniteEffectDuration
}

// MobEffectRegistry holds the ordered vanilla 26.1.2 BuiltInRegistries.MOB_EFFECT table.
type MobEffectRegistry struct {
	defs    []*MobEffectDef
	byID    map[string]*MobEffectDef
	byIndex map[int32]*MobEffectDef
}

var (
	defaultEffectRegOnce sync.Once
	defaultEffectReg     *MobEffectRegistry
)

// DefaultMobEffectRegistry returns the singleton 26.1.2 mob effect registry.
func DefaultMobEffectRegistry() *MobEffectRegistry {
	defaultEffectRegOnce.Do(func() {
		defaultEffectReg = buildVanillaMobEffectRegistry()
	})
	return defaultEffectReg
}

// All returns all registered mob effects in registry order.
func (r *MobEffectRegistry) All() []*MobEffectDef {
	if r == nil {
		return nil
	}
	out := make([]*MobEffectDef, len(r.defs))
	copy(out, r.defs)
	return out
}

// ByID looks up a mob effect definition by canonical or short identifier.
func (r *MobEffectRegistry) ByID(id string) (*MobEffectDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byID[CanonicalEffectID(id)]
	return def, ok
}

// ByIndex looks up a mob effect definition by its 0-based protocol registry ID.
func (r *MobEffectRegistry) ByIndex(index int32) (*MobEffectDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byIndex[index]
	return def, ok
}

// MobEffectByID looks up a mob effect in DefaultMobEffectRegistry by ID.
func MobEffectByID(id string) (*MobEffectDef, bool) {
	return DefaultMobEffectRegistry().ByID(id)
}

// MobEffectByIndex looks up a mob effect in DefaultMobEffectRegistry by registry index.
func MobEffectByIndex(index int32) (*MobEffectDef, bool) {
	return DefaultMobEffectRegistry().ByIndex(index)
}

// CanonicalEffectID normalizes a mob effect identifier to lowercase "minecraft:<path>" form.
func CanonicalEffectID(id string) string {
	if len(id) > 10 && id[:10] == "minecraft:" {
		clean := true
		for i := 10; i < len(id); i++ {
			c := id[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' || c >= 0x80 {
				clean = false
				break
			}
		}
		if clean {
			return id
		}
	}
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

func buildVanillaMobEffectRegistry() *MobEffectRegistry {
	// Exact registration order from net.minecraft.world.effect.MobEffects (26.1.2).
	entries := []struct {
		id      string
		cat     string
		color   int32
		instant bool
	}{
		{EffectSpeed, EffectCategoryBeneficial, 0x33EBFF, false},               // 0
		{EffectSlowness, EffectCategoryHarmful, 0x8BAFE0, false},               // 1
		{EffectHaste, EffectCategoryBeneficial, 0xD9C043, false},               // 2
		{EffectMiningFatigue, EffectCategoryHarmful, 0x4A4217, false},          // 3
		{EffectStrength, EffectCategoryBeneficial, 0xFFC700, false},            // 4
		{EffectInstantHealth, EffectCategoryBeneficial, 0xF82423, true},        // 5
		{EffectInstantDamage, EffectCategoryHarmful, 0xA9656A, true},           // 6
		{EffectJumpBoost, EffectCategoryBeneficial, 0xFDFF84, false},           // 7
		{EffectNausea, EffectCategoryHarmful, 0x551D4A, false},                 // 8
		{EffectRegeneration, EffectCategoryBeneficial, 0xCD5CAB, false},        // 9
		{EffectResistance, EffectCategoryBeneficial, 0x9146F0, false},          // 10
		{EffectFireResistance, EffectCategoryBeneficial, 0xFF9900, false},      // 11
		{EffectWaterBreathing, EffectCategoryBeneficial, 0x98DAC0, false},      // 12
		{EffectInvisibility, EffectCategoryBeneficial, 0xF6F6F6, false},        // 13
		{EffectBlindness, EffectCategoryHarmful, 0x1F1F23, false},              // 14
		{EffectNightVision, EffectCategoryBeneficial, 0xC2FF66, false},         // 15
		{EffectHunger, EffectCategoryHarmful, 0x587653, false},                 // 16
		{EffectWeakness, EffectCategoryHarmful, 0x484D48, false},               // 17
		{EffectPoison, EffectCategoryHarmful, 0x87A363, false},                 // 18
		{EffectWither, EffectCategoryHarmful, 0x736156, false},                 // 19
		{EffectHealthBoost, EffectCategoryBeneficial, 0xF87D23, false},         // 20
		{EffectAbsorption, EffectCategoryBeneficial, 0x2552A5, false},          // 21
		{EffectSaturation, EffectCategoryBeneficial, 0xF82423, true},           // 22
		{EffectGlowing, EffectCategoryNeutral, 0x94A061, false},                // 23
		{EffectLevitation, EffectCategoryHarmful, 0xCEFFFF, false},             // 24
		{EffectLuck, EffectCategoryBeneficial, 0x59C106, false},                // 25
		{EffectUnluck, EffectCategoryHarmful, 0xC0A44D, false},                 // 26
		{EffectSlowFalling, EffectCategoryBeneficial, 0xF3CFB9, false},         // 27
		{EffectConduitPower, EffectCategoryBeneficial, 0x1DC2D1, false},        // 28
		{EffectDolphinsGrace, EffectCategoryBeneficial, 0x88A3BE, false},       // 29
		{EffectBadOmen, EffectCategoryNeutral, 0x0B6138, false},                // 30
		{EffectHeroOfTheVillage, EffectCategoryBeneficial, 0x44FF44, false},    // 31
		{EffectDarkness, EffectCategoryHarmful, 0x292721, false},               // 32
		{EffectTrialOmen, EffectCategoryNeutral, 0x16A6A6, false},              // 33
		{EffectRaidOmen, EffectCategoryNeutral, 0xDE4058, false},               // 34
		{EffectWindCharged, EffectCategoryHarmful, 0xBDC9FF, false},            // 35
		{EffectWeaving, EffectCategoryHarmful, 0x78695A, false},                // 36
		{EffectOozing, EffectCategoryHarmful, 0x99FFA3, false},                 // 37
		{EffectInfested, EffectCategoryHarmful, 0x8C9B8C, false},               // 38
		{EffectBreathOfTheNautilus, EffectCategoryBeneficial, 0x00FFFE, false}, // 39
	}

	reg := &MobEffectRegistry{
		defs:    make([]*MobEffectDef, 0, len(entries)),
		byID:    make(map[string]*MobEffectDef, len(entries)),
		byIndex: make(map[int32]*MobEffectDef, len(entries)),
	}
	for i, e := range entries {
		def := &MobEffectDef{
			ID:            e.id,
			RegistryIndex: int32(i),
			Category:      e.cat,
			Color:         e.color,
			Instantaneous: e.instant,
		}
		reg.defs = append(reg.defs, def)
		reg.byID[e.id] = def
		reg.byIndex[int32(i)] = def
	}
	return reg
}

// PotionDef describes one registered potion in BuiltInRegistries.POTION.
type PotionDef struct {
	ID            string
	BaseName      string
	RegistryIndex int32
	Effects       []StatusEffectInstance
}

// PotionRegistry holds all vanilla 26.1.2 potion types in registry order.
type PotionRegistry struct {
	defs    []*PotionDef
	byID    map[string]*PotionDef
	byIndex map[int32]*PotionDef
}

var (
	defaultPotionRegOnce sync.Once
	defaultPotionReg     *PotionRegistry
)

// DefaultPotionRegistry returns the singleton vanilla 26.1.2 potion registry.
func DefaultPotionRegistry() *PotionRegistry {
	defaultPotionRegOnce.Do(func() {
		defaultPotionReg = buildVanillaPotionRegistry()
	})
	return defaultPotionReg
}

// All returns all registered potion definitions in registry order.
func (r *PotionRegistry) All() []*PotionDef {
	if r == nil {
		return nil
	}
	out := make([]*PotionDef, len(r.defs))
	copy(out, r.defs)
	return out
}

// ByID looks up a potion definition by canonical or short name.
func (r *PotionRegistry) ByID(id string) (*PotionDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byID[recipes.CanonicalPotionID(id)]
	return def, ok
}

// ByIndex looks up a potion definition by 0-based registry index.
func (r *PotionRegistry) ByIndex(index int32) (*PotionDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byIndex[index]
	return def, ok
}

// PotionByID looks up a potion in DefaultPotionRegistry by ID.
func PotionByID(id string) (*PotionDef, bool) {
	return DefaultPotionRegistry().ByID(id)
}

// PotionByIndex looks up a potion in DefaultPotionRegistry by 0-based registry index.
func PotionByIndex(index int32) (*PotionDef, bool) {
	return DefaultPotionRegistry().ByIndex(index)
}

// PotionEffects returns a copy of the status effects granted by potionID.
func PotionEffects(potionID string) []StatusEffectInstance {
	def, ok := PotionByID(potionID)
	if !ok || len(def.Effects) == 0 {
		return nil
	}
	out := make([]StatusEffectInstance, len(def.Effects))
	for i, e := range def.Effects {
		out[i] = e.Clone()
	}
	return out
}

// PotionHasInstantEffect reports whether any status effect of potionID is instantaneous.
func PotionHasInstantEffect(potionID string) bool {
	for _, eff := range PotionEffects(potionID) {
		if def, ok := MobEffectByID(eff.ID); ok && def.Instantaneous {
			return true
		}
	}
	return false
}

// PotionColor computes the blended 24-bit RGB color of potionID's effects
// (or DefaultPotionWaterColorRGB = 0x385DC6 when potionID has no effects),
// matching vanilla PotionContents.getColor.
func PotionColor(potionID string) int32 {
	effects := PotionEffects(potionID)
	if len(effects) == 0 {
		return DefaultPotionWaterColorRGB
	}
	var sumR, sumG, sumB, totalWeight int32
	for _, eff := range effects {
		def, ok := MobEffectByID(eff.ID)
		if !ok || !eff.ShowParticles {
			continue
		}
		weight := eff.Amplifier + 1
		if weight < 1 {
			weight = 1
		}
		c := def.Color & 0xFFFFFF
		sumR += ((c >> 16) & 0xFF) * weight
		sumG += ((c >> 8) & 0xFF) * weight
		sumB += (c & 0xFF) * weight
		totalWeight += weight
	}
	if totalWeight <= 0 {
		return DefaultPotionWaterColorRGB
	}
	r := (sumR / totalWeight) & 0xFF
	g := (sumG / totalWeight) & 0xFF
	b := (sumB / totalWeight) & 0xFF
	return (r << 16) | (g << 8) | b
}

func buildVanillaPotionRegistry() *PotionRegistry {
	eff := NewStatusEffectInstance
	// Exact registration order from net.minecraft.world.item.alchemy.Potions (26.1.2).
	entries := []struct {
		id       string
		baseName string
		effects  []StatusEffectInstance
	}{
		{recipes.PotionWater, "water", nil},
		{recipes.PotionMundane, "mundane", nil},
		{recipes.PotionThick, "thick", nil},
		{recipes.PotionAwkward, "awkward", nil},
		{recipes.PotionNightVision, "night_vision", []StatusEffectInstance{eff(EffectNightVision, 3600, 0)}},
		{recipes.PotionLongNightVision, "night_vision", []StatusEffectInstance{eff(EffectNightVision, 9600, 0)}},
		{recipes.PotionInvisibility, "invisibility", []StatusEffectInstance{eff(EffectInvisibility, 3600, 0)}},
		{recipes.PotionLongInvisibility, "invisibility", []StatusEffectInstance{eff(EffectInvisibility, 9600, 0)}},
		{recipes.PotionLeaping, "leaping", []StatusEffectInstance{eff(EffectJumpBoost, 3600, 0)}},
		{recipes.PotionLongLeaping, "leaping", []StatusEffectInstance{eff(EffectJumpBoost, 9600, 0)}},
		{recipes.PotionStrongLeaping, "leaping", []StatusEffectInstance{eff(EffectJumpBoost, 1800, 1)}},
		{recipes.PotionFireResistance, "fire_resistance", []StatusEffectInstance{eff(EffectFireResistance, 3600, 0)}},
		{recipes.PotionLongFireResistance, "fire_resistance", []StatusEffectInstance{eff(EffectFireResistance, 9600, 0)}},
		{recipes.PotionSwiftness, "swiftness", []StatusEffectInstance{eff(EffectSpeed, 3600, 0)}},
		{recipes.PotionLongSwiftness, "swiftness", []StatusEffectInstance{eff(EffectSpeed, 9600, 0)}},
		{recipes.PotionStrongSwiftness, "swiftness", []StatusEffectInstance{eff(EffectSpeed, 1800, 1)}},
		{recipes.PotionSlowness, "slowness", []StatusEffectInstance{eff(EffectSlowness, 1800, 0)}},
		{recipes.PotionLongSlowness, "slowness", []StatusEffectInstance{eff(EffectSlowness, 4800, 0)}},
		{recipes.PotionStrongSlowness, "slowness", []StatusEffectInstance{eff(EffectSlowness, 400, 3)}},
		{recipes.PotionTurtleMaster, "turtle_master", []StatusEffectInstance{
			eff(EffectSlowness, 400, 3),
			eff(EffectResistance, 400, 2),
		}},
		{recipes.PotionLongTurtleMaster, "turtle_master", []StatusEffectInstance{
			eff(EffectSlowness, 800, 3),
			eff(EffectResistance, 800, 2),
		}},
		{recipes.PotionStrongTurtleMaster, "turtle_master", []StatusEffectInstance{
			eff(EffectSlowness, 400, 5),
			eff(EffectResistance, 400, 3),
		}},
		{recipes.PotionWaterBreathing, "water_breathing", []StatusEffectInstance{eff(EffectWaterBreathing, 3600, 0)}},
		{recipes.PotionLongWaterBreathing, "water_breathing", []StatusEffectInstance{eff(EffectWaterBreathing, 9600, 0)}},
		{recipes.PotionHealing, "healing", []StatusEffectInstance{eff(EffectInstantHealth, 1, 0)}},
		{recipes.PotionStrongHealing, "healing", []StatusEffectInstance{eff(EffectInstantHealth, 1, 1)}},
		{recipes.PotionHarming, "harming", []StatusEffectInstance{eff(EffectInstantDamage, 1, 0)}},
		{recipes.PotionStrongHarming, "harming", []StatusEffectInstance{eff(EffectInstantDamage, 1, 1)}},
		{recipes.PotionPoison, "poison", []StatusEffectInstance{eff(EffectPoison, 900, 0)}},
		{recipes.PotionLongPoison, "poison", []StatusEffectInstance{eff(EffectPoison, 1800, 0)}},
		{recipes.PotionStrongPoison, "poison", []StatusEffectInstance{eff(EffectPoison, 432, 1)}},
		{recipes.PotionRegeneration, "regeneration", []StatusEffectInstance{eff(EffectRegeneration, 900, 0)}},
		{recipes.PotionLongRegeneration, "regeneration", []StatusEffectInstance{eff(EffectRegeneration, 1800, 0)}},
		{recipes.PotionStrongRegeneration, "regeneration", []StatusEffectInstance{eff(EffectRegeneration, 450, 1)}},
		{recipes.PotionStrength, "strength", []StatusEffectInstance{eff(EffectStrength, 3600, 0)}},
		{recipes.PotionLongStrength, "strength", []StatusEffectInstance{eff(EffectStrength, 9600, 0)}},
		{recipes.PotionStrongStrength, "strength", []StatusEffectInstance{eff(EffectStrength, 1800, 1)}},
		{recipes.PotionWeakness, "weakness", []StatusEffectInstance{eff(EffectWeakness, 1800, 0)}},
		{recipes.PotionLongWeakness, "weakness", []StatusEffectInstance{eff(EffectWeakness, 4800, 0)}},
		{recipes.PotionLuck, "luck", []StatusEffectInstance{eff(EffectLuck, 6000, 0)}},
		{recipes.PotionSlowFalling, "slow_falling", []StatusEffectInstance{eff(EffectSlowFalling, 1800, 0)}},
		{recipes.PotionLongSlowFalling, "slow_falling", []StatusEffectInstance{eff(EffectSlowFalling, 4800, 0)}},
		{recipes.PotionWindCharged, "wind_charged", []StatusEffectInstance{eff(EffectWindCharged, 3600, 0)}},
		{recipes.PotionWeaving, "weaving", []StatusEffectInstance{eff(EffectWeaving, 3600, 0)}},
		{recipes.PotionOozing, "oozing", []StatusEffectInstance{eff(EffectOozing, 3600, 0)}},
		{recipes.PotionInfested, "infested", []StatusEffectInstance{eff(EffectInfested, 3600, 0)}},
	}

	reg := &PotionRegistry{
		defs:    make([]*PotionDef, 0, len(entries)),
		byID:    make(map[string]*PotionDef, len(entries)),
		byIndex: make(map[int32]*PotionDef, len(entries)),
	}
	for i, e := range entries {
		def := &PotionDef{
			ID:            e.id,
			BaseName:      e.baseName,
			RegistryIndex: int32(i),
			Effects:       e.effects,
		}
		reg.defs = append(reg.defs, def)
		reg.byID[e.id] = def
		reg.byIndex[int32(i)] = def
	}
	return reg
}

// IsPotionItem reports whether stack is a potion, splash_potion, or lingering_potion.
func IsPotionItem(stack world.ItemStack) bool {
	return recipes.IsPotionItem(stack)
}

// IsDrinkablePotionItem reports whether stack is a drinkable minecraft:potion.
func IsDrinkablePotionItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && stack.ResolvedID() == "minecraft:potion"
}

// IsSplashPotionItem reports whether stack is a minecraft:splash_potion.
func IsSplashPotionItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && stack.ResolvedID() == "minecraft:splash_potion"
}

// IsLingeringPotionItem reports whether stack is a minecraft:lingering_potion.
func IsLingeringPotionItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && stack.ResolvedID() == "minecraft:lingering_potion"
}

// IsMilkBucketItem reports whether stack is a minecraft:milk_bucket.
func IsMilkBucketItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && stack.ResolvedID() == "minecraft:milk_bucket"
}

// IsPotionOrTippedArrowItem reports whether stack carries a `minecraft:potion_contents`
// component (`minecraft:potion`, `minecraft:splash_potion`, `minecraft:lingering_potion`,
// or `minecraft:tipped_arrow`).
func IsPotionOrTippedArrowItem(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	switch stack.ResolvedID() {
	case "minecraft:potion", "minecraft:splash_potion", "minecraft:lingering_potion", "minecraft:tipped_arrow":
		return true
	default:
		return false
	}
}

// PotionContentsComponent represents the protocol 775 `minecraft:potion_contents`
// (DataComponentPotionContents = 51) data component payload.
type PotionContentsComponent struct {
	PotionID      string
	HasColor      bool
	CustomColor   int32
	CustomEffects []StatusEffectInstance
	CustomName    string
}

// EncodePotionContentsComponent writes the protocol 775 `PotionContents.STREAM_CODEC`
// payload for DataComponentPotionContents (51):
//   - Bool(hasPotion) + [if true: VarInt(potionRegistryIndex)]
//   - Bool(hasCustomColor) + [if true: Int32(customColor)]
//   - VarInt(len(customEffects)) + MobEffectInstance[len]
//   - Bool(hasCustomName) + [if true: String(customName)]
func EncodePotionContentsComponent(w *protocol.Writer, pc PotionContentsComponent) {
	potID := strings.TrimSpace(pc.PotionID)
	if potID != "" {
		if def, ok := PotionByID(potID); ok {
			w.Bool(true)
			w.VarInt(def.RegistryIndex)
		} else {
			w.Bool(true)
			w.VarInt(0) // fallback to water (index 0)
		}
	} else {
		w.Bool(false)
	}
	if pc.HasColor {
		w.Bool(true)
		w.Int32(pc.CustomColor)
	} else {
		w.Bool(false)
	}
	w.VarInt(int32(len(pc.CustomEffects)))
	for _, eff := range pc.CustomEffects {
		effIdx := int32(0)
		if def, ok := MobEffectByID(eff.ID); ok {
			effIdx = def.RegistryIndex
		}
		w.VarInt(effIdx)
		w.VarInt(eff.Amplifier)
		w.VarInt(eff.Duration)
		w.Bool(eff.Ambient)
		w.Bool(eff.ShowParticles)
		w.Bool(eff.ShowIcon)
		w.Bool(false) // no hiddenEffect
	}
	if pc.CustomName != "" {
		w.Bool(true)
		w.String(pc.CustomName)
	} else {
		w.Bool(false)
	}
}

// DecodePotionContentsComponent reads the protocol 775 `PotionContents.STREAM_CODEC`
// payload for DataComponentPotionContents (51).
func DecodePotionContentsComponent(r *protocol.Reader) (PotionContentsComponent, error) {
	var pc PotionContentsComponent
	hasPotion, err := r.Bool()
	if err != nil {
		return pc, err
	}
	if hasPotion {
		regIdx, err := r.VarInt()
		if err != nil {
			return pc, err
		}
		if def, ok := PotionByIndex(regIdx); ok {
			pc.PotionID = def.ID
		} else {
			pc.PotionID = recipes.PotionWater
		}
	}
	hasColor, err := r.Bool()
	if err != nil {
		return pc, err
	}
	if hasColor {
		col, err := r.Int32()
		if err != nil {
			return pc, err
		}
		pc.HasColor = true
		pc.CustomColor = col
	}
	effCount, err := r.VarInt()
	if err != nil {
		return pc, err
	}
	if effCount < 0 || effCount > 64 {
		return pc, fmt.Errorf("itemmeta: invalid potion custom effect count %d", effCount)
	}
	for i := int32(0); i < effCount; i++ {
		effIdx, err := r.VarInt()
		if err != nil {
			return pc, err
		}
		amp, err := r.VarInt()
		if err != nil {
			return pc, err
		}
		dur, err := r.VarInt()
		if err != nil {
			return pc, err
		}
		ambient, err := r.Bool()
		if err != nil {
			return pc, err
		}
		showPart, err := r.Bool()
		if err != nil {
			return pc, err
		}
		showIcon, err := r.Bool()
		if err != nil {
			return pc, err
		}
		hasHidden, err := r.Bool()
		if err != nil {
			return pc, err
		}
		if hasHidden {
			return pc, fmt.Errorf("itemmeta: nested hiddenEffect not supported in DecodePotionContentsComponent")
		}
		effID := EffectSpeed
		if def, ok := MobEffectByIndex(effIdx); ok {
			effID = def.ID
		}
		pc.CustomEffects = append(pc.CustomEffects, StatusEffectInstance{
			ID:            effID,
			Amplifier:     amp,
			Duration:      dur,
			Ambient:       ambient,
			ShowParticles: showPart,
			ShowIcon:      showIcon,
		})
	}
	hasName, err := r.Bool()
	if err != nil {
		return pc, err
	}
	if hasName {
		name, err := r.String()
		if err != nil {
			return pc, err
		}
		pc.CustomName = name
	}
	return pc, nil
}

// EncodeSlotWithPotionContents writes a protocol 775 ItemStack carrying a
// `minecraft:potion_contents` (DataComponentPotionContents = 51) component.
func EncodeSlotWithPotionContents(w *protocol.Writer, stack world.ItemStack, potionID string) {
	if stack.IsEmpty() {
		w.VarInt(0)
		return
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		w.VarInt(0)
		return
	}
	pot := recipes.CanonicalPotionID(potionID)
	if pot == "" {
		pot = recipes.PotionWater
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(1) // 1 added component
	w.VarInt(0) // 0 removed components
	w.VarInt(DataComponentPotionContents)
	EncodePotionContentsComponent(w, PotionContentsComponent{PotionID: pot})
}

// DecodeSlotWithPotionContents reads a protocol 775 ItemStack carrying a
// `minecraft:potion_contents` (51) component.
func DecodeSlotWithPotionContents(r *protocol.Reader) (world.ItemStack, PotionContentsComponent, error) {
	count, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, PotionContentsComponent{}, err
	}
	if count <= 0 {
		return world.ItemStack{}, PotionContentsComponent{}, nil
	}
	itemID, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, PotionContentsComponent{}, err
	}
	added, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, PotionContentsComponent{}, err
	}
	removed, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, PotionContentsComponent{}, err
	}
	if added < 0 || added > 64 || removed < 0 || removed > 64 {
		return world.ItemStack{}, PotionContentsComponent{}, fmt.Errorf("itemmeta: invalid potion slot component counts (%d, %d)", added, removed)
	}
	var pc PotionContentsComponent
	for i := int32(0); i < added; i++ {
		compType, err := r.VarInt()
		if err != nil {
			return world.ItemStack{}, PotionContentsComponent{}, err
		}
		if compType != DataComponentPotionContents {
			return world.ItemStack{}, PotionContentsComponent{}, fmt.Errorf("itemmeta: unexpected component %d in DecodeSlotWithPotionContents", compType)
		}
		pc, err = DecodePotionContentsComponent(r)
		if err != nil {
			return world.ItemStack{}, PotionContentsComponent{}, err
		}
	}
	for i := int32(0); i < removed; i++ {
		if _, err := r.VarInt(); err != nil {
			return world.ItemStack{}, PotionContentsComponent{}, err
		}
	}
	return world.NewItemStack(itemID, count), pc, nil
}
