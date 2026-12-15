package recipes

import (
	"strings"
	"sync"

	"regionio/internal/world"
)

// Canonical vanilla 26.1.2 potion identifiers (BuiltInRegistries.POTION).
const (
	PotionWater              = "minecraft:water"
	PotionMundane            = "minecraft:mundane"
	PotionThick              = "minecraft:thick"
	PotionAwkward            = "minecraft:awkward"
	PotionNightVision        = "minecraft:night_vision"
	PotionLongNightVision    = "minecraft:long_night_vision"
	PotionInvisibility       = "minecraft:invisibility"
	PotionLongInvisibility   = "minecraft:long_invisibility"
	PotionLeaping            = "minecraft:leaping"
	PotionLongLeaping        = "minecraft:long_leaping"
	PotionStrongLeaping      = "minecraft:strong_leaping"
	PotionFireResistance     = "minecraft:fire_resistance"
	PotionLongFireResistance = "minecraft:long_fire_resistance"
	PotionSwiftness          = "minecraft:swiftness"
	PotionLongSwiftness      = "minecraft:long_swiftness"
	PotionStrongSwiftness    = "minecraft:strong_swiftness"
	PotionSlowness           = "minecraft:slowness"
	PotionLongSlowness       = "minecraft:long_slowness"
	PotionStrongSlowness     = "minecraft:strong_slowness"
	PotionTurtleMaster       = "minecraft:turtle_master"
	PotionLongTurtleMaster   = "minecraft:long_turtle_master"
	PotionStrongTurtleMaster = "minecraft:strong_turtle_master"
	PotionWaterBreathing     = "minecraft:water_breathing"
	PotionLongWaterBreathing = "minecraft:long_water_breathing"
	PotionHealing            = "minecraft:healing"
	PotionStrongHealing      = "minecraft:strong_healing"
	PotionHarming            = "minecraft:harming"
	PotionStrongHarming      = "minecraft:strong_harming"
	PotionPoison             = "minecraft:poison"
	PotionLongPoison         = "minecraft:long_poison"
	PotionStrongPoison       = "minecraft:strong_poison"
	PotionRegeneration       = "minecraft:regeneration"
	PotionLongRegeneration   = "minecraft:long_regeneration"
	PotionStrongRegeneration = "minecraft:strong_regeneration"
	PotionStrength           = "minecraft:strength"
	PotionLongStrength       = "minecraft:long_strength"
	PotionStrongStrength     = "minecraft:strong_strength"
	PotionWeakness           = "minecraft:weakness"
	PotionLongWeakness       = "minecraft:long_weakness"
	PotionLuck               = "minecraft:luck"
	PotionSlowFalling        = "minecraft:slow_falling"
	PotionLongSlowFalling    = "minecraft:long_slow_falling"
	PotionWindCharged        = "minecraft:wind_charged"
	PotionWeaving            = "minecraft:weaving"
	PotionOozing             = "minecraft:oozing"
	PotionInfested           = "minecraft:infested"
)

// CanonicalPotionID normalizes a potion resource identifier, defaulting empty to minecraft:water.
func CanonicalPotionID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return PotionWater
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

// IsPotionItem reports whether stack is a potion, splash_potion, or lingering_potion.
func IsPotionItem(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	switch stack.ResolvedID() {
	case "minecraft:potion", "minecraft:splash_potion", "minecraft:lingering_potion":
		return true
	default:
		return false
	}
}

// --- Brewing Recipe Registry (Vanilla 26.1.2 PotionBrewing) ---

// BrewingMix represents one potion or container conversion rule.
type BrewingMix struct {
	From    string
	Reagent string
	To      string
}

type brewingMixKey struct {
	from    string
	reagent string
}

// BrewingRecipeRegistry holds the vanilla 26.1.2 container and potion brewing mixes.
type BrewingRecipeRegistry struct {
	containerMixes []BrewingMix
	potionMixes    []BrewingMix
	reagents       map[string]bool

	// Precomputed O(1) lookup tables (immutable after build).
	potionMixMap      map[brewingMixKey]string
	containerMixMap   map[brewingMixKey]string
	reagentByItemID   []bool
	reagentNameByID   []string
	blazePowderItemID int32
	dragonBreathID    int32
	potionItemID      int32
	splashPotionID    int32
	lingeringPotionID int32
	glassBottleID     int32
	potionStack       world.ItemStack
	splashStack       world.ItemStack
	lingeringStack    world.ItemStack
	glassBottleStack  world.ItemStack
}

var (
	defaultBrewingOnce sync.Once
	defaultBrewingReg  *BrewingRecipeRegistry
)

// DefaultBrewingRegistry returns the singleton vanilla 26.1.2 brewing recipe registry.
func DefaultBrewingRegistry() *BrewingRecipeRegistry {
	defaultBrewingOnce.Do(func() {
		defaultBrewingReg = buildVanillaBrewingRegistry()
	})
	return defaultBrewingReg
}

// NormalizeBrewingItem normalizes a brewing item identifier to lowercase canonical form.
func NormalizeBrewingItem(name string) string {
	if name == "" {
		return ""
	}
	if len(name) > 10 && name[0] == 'm' && name[:10] == "minecraft:" {
		clean := true
		for i := 10; i < len(name); i++ {
			c := name[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' {
				clean = false
				break
			}
		}
		if clean {
			return name
		}
	}
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		return ""
	}
	if !strings.Contains(name, ":") {
		return "minecraft:" + name
	}
	return name
}

func normalizeBrewingItem(name string) string {
	return NormalizeBrewingItem(name)
}

func fastBrewingPotionID(id string) string {
	if id == "" {
		return PotionWater
	}
	if len(id) > 10 && id[0] == 'm' && id[:10] == "minecraft:" {
		clean := true
		for i := 10; i < len(id); i++ {
			c := id[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' {
				clean = false
				break
			}
		}
		if clean {
			return id
		}
	}
	return CanonicalPotionID(id)
}

func buildVanillaBrewingRegistry() *BrewingRecipeRegistry {
	// Ensure all 26.1.2 item IDs are registered before indexing item IDs.
	_ = MustDefaultRecipePack("brewing recipes")

	reg := &BrewingRecipeRegistry{
		reagents:        make(map[string]bool, 24),
		potionMixMap:    make(map[brewingMixKey]string, 96),
		containerMixMap: make(map[brewingMixKey]string, 4),
	}
	addContainer := func(fromItem, reagent, toItem string) {
		f := normalizeBrewingItem(fromItem)
		r := normalizeBrewingItem(reagent)
		t := normalizeBrewingItem(toItem)
		reg.containerMixes = append(reg.containerMixes, BrewingMix{From: f, Reagent: r, To: t})
		reg.reagents[r] = true
		k := brewingMixKey{from: f, reagent: r}
		if _, exists := reg.containerMixMap[k]; !exists {
			reg.containerMixMap[k] = t
		}
	}
	addPotion := func(fromPotion, reagent, toPotion string) {
		f := CanonicalPotionID(fromPotion)
		r := normalizeBrewingItem(reagent)
		t := CanonicalPotionID(toPotion)
		reg.potionMixes = append(reg.potionMixes, BrewingMix{From: f, Reagent: r, To: t})
		reg.reagents[r] = true
		k := brewingMixKey{from: f, reagent: r}
		if _, exists := reg.potionMixMap[k]; !exists {
			reg.potionMixMap[k] = t
		}
	}
	addStartMix := func(reagent, effectPotion string) {
		addPotion(PotionWater, reagent, PotionMundane)
		addPotion(PotionAwkward, reagent, effectPotion)
	}

	// 1. Container conversions: potion -> splash_potion -> lingering_potion
	addContainer("minecraft:potion", "minecraft:gunpowder", "minecraft:splash_potion")
	addContainer("minecraft:splash_potion", "minecraft:dragon_breath", "minecraft:lingering_potion")

	// 2. Base mixes from water
	addPotion(PotionWater, "minecraft:nether_wart", PotionAwkward)
	addPotion(PotionWater, "minecraft:redstone", PotionMundane)
	addPotion(PotionWater, "minecraft:glowstone_dust", PotionThick)
	addPotion(PotionWater, "minecraft:fermented_spider_eye", PotionWeakness)

	// 3. Awkward -> Effect potions (and Water -> Mundane for each reagent)
	addStartMix("minecraft:golden_carrot", PotionNightVision)
	addStartMix("minecraft:magma_cream", PotionFireResistance)
	addStartMix("minecraft:rabbit_foot", PotionLeaping)
	addStartMix("minecraft:sugar", PotionSwiftness)
	addStartMix("minecraft:turtle_helmet", PotionTurtleMaster)
	addStartMix("minecraft:pufferfish", PotionWaterBreathing)
	addStartMix("minecraft:glistering_melon_slice", PotionHealing)
	addStartMix("minecraft:spider_eye", PotionPoison)
	addStartMix("minecraft:ghast_tear", PotionRegeneration)
	addStartMix("minecraft:blaze_powder", PotionStrength)
	addStartMix("minecraft:phantom_membrane", PotionSlowFalling)
	addStartMix("minecraft:breeze_rod", PotionWindCharged)
	addStartMix("minecraft:cobweb", PotionWeaving)
	addStartMix("minecraft:slime_block", PotionOozing)
	addStartMix("minecraft:stone", PotionInfested)
	addPotion(PotionAwkward, "minecraft:fermented_spider_eye", PotionWeakness)

	// 4. Redstone duration extension (base -> long_*)
	addPotion(PotionNightVision, "minecraft:redstone", PotionLongNightVision)
	addPotion(PotionInvisibility, "minecraft:redstone", PotionLongInvisibility)
	addPotion(PotionLeaping, "minecraft:redstone", PotionLongLeaping)
	addPotion(PotionFireResistance, "minecraft:redstone", PotionLongFireResistance)
	addPotion(PotionSwiftness, "minecraft:redstone", PotionLongSwiftness)
	addPotion(PotionSlowness, "minecraft:redstone", PotionLongSlowness)
	addPotion(PotionTurtleMaster, "minecraft:redstone", PotionLongTurtleMaster)
	addPotion(PotionWaterBreathing, "minecraft:redstone", PotionLongWaterBreathing)
	addPotion(PotionPoison, "minecraft:redstone", PotionLongPoison)
	addPotion(PotionRegeneration, "minecraft:redstone", PotionLongRegeneration)
	addPotion(PotionStrength, "minecraft:redstone", PotionLongStrength)
	addPotion(PotionWeakness, "minecraft:redstone", PotionLongWeakness)
	addPotion(PotionSlowFalling, "minecraft:redstone", PotionLongSlowFalling)

	// 5. Glowstone amplification (base -> strong_*)
	addPotion(PotionLeaping, "minecraft:glowstone_dust", PotionStrongLeaping)
	addPotion(PotionSwiftness, "minecraft:glowstone_dust", PotionStrongSwiftness)
	addPotion(PotionSlowness, "minecraft:glowstone_dust", PotionStrongSlowness)
	addPotion(PotionTurtleMaster, "minecraft:glowstone_dust", PotionStrongTurtleMaster)
	addPotion(PotionHealing, "minecraft:glowstone_dust", PotionStrongHealing)
	addPotion(PotionHarming, "minecraft:glowstone_dust", PotionStrongHarming)
	addPotion(PotionPoison, "minecraft:glowstone_dust", PotionStrongPoison)
	addPotion(PotionRegeneration, "minecraft:glowstone_dust", PotionStrongRegeneration)
	addPotion(PotionStrength, "minecraft:glowstone_dust", PotionStrongStrength)

	// 6. Fermented spider eye corruption
	addPotion(PotionNightVision, "minecraft:fermented_spider_eye", PotionInvisibility)
	addPotion(PotionLongNightVision, "minecraft:fermented_spider_eye", PotionLongInvisibility)
	addPotion(PotionLeaping, "minecraft:fermented_spider_eye", PotionSlowness)
	addPotion(PotionLongLeaping, "minecraft:fermented_spider_eye", PotionLongSlowness)
	addPotion(PotionSwiftness, "minecraft:fermented_spider_eye", PotionSlowness)
	addPotion(PotionLongSwiftness, "minecraft:fermented_spider_eye", PotionLongSlowness)
	addPotion(PotionHealing, "minecraft:fermented_spider_eye", PotionHarming)
	addPotion(PotionStrongHealing, "minecraft:fermented_spider_eye", PotionStrongHarming)
	addPotion(PotionPoison, "minecraft:fermented_spider_eye", PotionHarming)
	addPotion(PotionLongPoison, "minecraft:fermented_spider_eye", PotionHarming)
	addPotion(PotionStrongPoison, "minecraft:fermented_spider_eye", PotionStrongHarming)

	// Precompute item-ID tables for O(1) lookup on hot tick/recipe paths.
	maxID := int32(0)
	for reagent := range reg.reagents {
		if id, ok := world.ItemNameToID(reagent); ok && id > maxID {
			maxID = id
		}
	}
	if maxID > 0 {
		reg.reagentByItemID = make([]bool, int(maxID)+1)
		reg.reagentNameByID = make([]string, int(maxID)+1)
		for reagent := range reg.reagents {
			if id, ok := world.ItemNameToID(reagent); ok && id > 0 {
				reg.reagentByItemID[id] = true
				reg.reagentNameByID[id] = reagent
			}
		}
	}
	if id, ok := world.ItemNameToID("minecraft:blaze_powder"); ok {
		reg.blazePowderItemID = id
	}
	if id, ok := world.ItemNameToID("minecraft:dragon_breath"); ok {
		reg.dragonBreathID = id
	}
	if id, ok := world.ItemNameToID("minecraft:potion"); ok {
		reg.potionItemID = id
	}
	if id, ok := world.ItemNameToID("minecraft:splash_potion"); ok {
		reg.splashPotionID = id
	}
	if id, ok := world.ItemNameToID("minecraft:lingering_potion"); ok {
		reg.lingeringPotionID = id
	}
	if id, ok := world.ItemNameToID("minecraft:glass_bottle"); ok {
		reg.glassBottleID = id
	}
	reg.potionStack = world.NewNamedItemStack("minecraft:potion", 1)
	reg.splashStack = world.NewNamedItemStack("minecraft:splash_potion", 1)
	reg.lingeringStack = world.NewNamedItemStack("minecraft:lingering_potion", 1)
	reg.glassBottleStack = world.NewNamedItemStack("minecraft:glass_bottle", 1)

	return reg
}

// ResolveReagentName resolves stack to its canonical brewing reagent name and reports
// whether it is a registered reagent.
func (r *BrewingRecipeRegistry) ResolveReagentName(stack world.ItemStack) (string, bool) {
	if r == nil || stack.IsEmpty() {
		return "", false
	}
	if stack.ItemID > 0 && int(stack.ItemID) < len(r.reagentByItemID) && r.reagentByItemID[stack.ItemID] {
		name := r.reagentNameByID[stack.ItemID]
		if stack.ID == "" || stack.ID == name {
			return name, true
		}
	}
	name := normalizeBrewingItem(stack.ResolvedID())
	return name, r.reagents[name]
}

func (r *BrewingRecipeRegistry) resolvePotionBottleName(stack world.ItemStack) (string, bool) {
	if stack.IsEmpty() {
		return "", false
	}
	if r != nil && stack.ItemID > 0 {
		switch stack.ItemID {
		case r.potionItemID:
			if stack.ID == "" || stack.ID == "minecraft:potion" {
				return "minecraft:potion", true
			}
		case r.splashPotionID:
			if stack.ID == "" || stack.ID == "minecraft:splash_potion" {
				return "minecraft:splash_potion", true
			}
		case r.lingeringPotionID:
			if stack.ID == "" || stack.ID == "minecraft:lingering_potion" {
				return "minecraft:lingering_potion", true
			}
		}
	}
	if !IsPotionItem(stack) {
		return "", false
	}
	return normalizeBrewingItem(stack.ResolvedID()), true
}

func (r *BrewingRecipeRegistry) singleBottleStack(itemName string) world.ItemStack {
	if r != nil {
		switch itemName {
		case "minecraft:potion":
			return r.potionStack
		case "minecraft:splash_potion":
			return r.splashStack
		case "minecraft:lingering_potion":
			return r.lingeringStack
		case "minecraft:glass_bottle":
			return r.glassBottleStack
		}
	}
	return world.NewNamedItemStack(itemName, 1)
}

// GlassBottleStack returns the pre-resolved single minecraft:glass_bottle stack.
func (r *BrewingRecipeRegistry) GlassBottleStack() world.ItemStack {
	if r != nil && !r.glassBottleStack.IsEmpty() {
		return r.glassBottleStack
	}
	return world.NewNamedItemStack("minecraft:glass_bottle", 1)
}

// IsFuelStack reports whether stack is minecraft:blaze_powder.
func (r *BrewingRecipeRegistry) IsFuelStack(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if r != nil && r.blazePowderItemID > 0 && stack.ItemID == r.blazePowderItemID &&
		(stack.ID == "" || stack.ID == "minecraft:blaze_powder") {
		return true
	}
	return normalizeBrewingItem(stack.ResolvedID()) == "minecraft:blaze_powder"
}

// IsDragonBreathStack reports whether stack is minecraft:dragon_breath.
func (r *BrewingRecipeRegistry) IsDragonBreathStack(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if r != nil && r.dragonBreathID > 0 && stack.ItemID == r.dragonBreathID &&
		(stack.ID == "" || stack.ID == "minecraft:dragon_breath") {
		return true
	}
	return normalizeBrewingItem(stack.ResolvedID()) == "minecraft:dragon_breath"
}

// ContainerMixes returns a copy of all registered container mixes.
func (r *BrewingRecipeRegistry) ContainerMixes() []BrewingMix {
	if r == nil {
		return nil
	}
	out := make([]BrewingMix, len(r.containerMixes))
	copy(out, r.containerMixes)
	return out
}

// PotionMixes returns a copy of all registered potion mixes.
func (r *BrewingRecipeRegistry) PotionMixes() []BrewingMix {
	if r == nil {
		return nil
	}
	out := make([]BrewingMix, len(r.potionMixes))
	copy(out, r.potionMixes)
	return out
}

// IsIngredient reports whether itemStack is a valid brewing reagent in any
// container or potion mix.
func (r *BrewingRecipeRegistry) IsIngredient(stack world.ItemStack) bool {
	_, ok := r.ResolveReagentName(stack)
	return ok
}

// CanMixWithReagent reports whether bottleStack with potionType has a valid mix
// for the already-resolved canonical reagent name.
func (r *BrewingRecipeRegistry) CanMixWithReagent(bottleStack world.ItemStack, potionType, reagent string) bool {
	if r == nil {
		return false
	}
	inItem, isPotion := r.resolvePotionBottleName(bottleStack)
	if !isPotion {
		return false
	}
	inPotion := fastBrewingPotionID(potionType)
	if _, ok := r.potionMixMap[brewingMixKey{from: inPotion, reagent: reagent}]; ok {
		return true
	}
	if _, ok := r.containerMixMap[brewingMixKey{from: inItem, reagent: reagent}]; ok {
		return true
	}
	return false
}

// Mix evaluates brewing a single bottle (bottleStack with potionType) using
// ingredient. It returns the resulting bottle item stack, resulting canonical
// potion type, and true if a valid recipe exists.
func (r *BrewingRecipeRegistry) Mix(bottleStack world.ItemStack, potionType string, ingredient world.ItemStack) (outStack world.ItemStack, outPotion string, ok bool) {
	if r == nil || bottleStack.IsEmpty() || ingredient.IsEmpty() {
		return world.ItemStack{}, "", false
	}
	inItem, isPotion := r.resolvePotionBottleName(bottleStack)
	if !isPotion {
		return world.ItemStack{}, "", false
	}
	reagent, isReagent := r.ResolveReagentName(ingredient)
	if !isReagent {
		return world.ItemStack{}, "", false
	}
	inPotion := fastBrewingPotionID(potionType)

	// 1. Check potion mix first (e.g. water + nether_wart -> awkward).
	if r.potionMixMap != nil {
		if toPotion, found := r.potionMixMap[brewingMixKey{from: inPotion, reagent: reagent}]; found {
			return r.singleBottleStack(inItem), toPotion, true
		}
	} else {
		for _, pm := range r.potionMixes {
			if pm.From == inPotion && pm.Reagent == reagent {
				return world.NewNamedItemStack(inItem, 1), pm.To, true
			}
		}
	}

	// 2. Check container mix (e.g. potion + gunpowder -> splash_potion).
	if r.containerMixMap != nil {
		if toItem, found := r.containerMixMap[brewingMixKey{from: inItem, reagent: reagent}]; found {
			return r.singleBottleStack(toItem), inPotion, true
		}
	} else {
		for _, cm := range r.containerMixes {
			if cm.From == inItem && cm.Reagent == reagent {
				return world.NewNamedItemStack(cm.To, 1), inPotion, true
			}
		}
	}

	return world.ItemStack{}, "", false
}

// IsBrewingIngredient reports whether stack can be placed in the top ingredient
// slot (slot 3) of a brewing stand.
func IsBrewingIngredient(stack world.ItemStack) bool {
	return DefaultBrewingRegistry().IsIngredient(stack)
}

// IsBrewingFuel reports whether stack can be placed in the fuel slot (slot 4)
// of a brewing stand (minecraft:blaze_powder).
func IsBrewingFuel(stack world.ItemStack) bool {
	return DefaultBrewingRegistry().IsFuelStack(stack)
}

// CanPlaceInBrewingBottleSlot reports whether stack is allowed in one of the
// three bottle slots (0, 1, 2) of a brewing stand, matching
// BrewingStandMenu$PotionSlot.mayPlaceItem.
func CanPlaceInBrewingBottleSlot(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	reg := DefaultBrewingRegistry()
	if stack.ItemID > 0 {
		switch stack.ItemID {
		case reg.potionItemID, reg.splashPotionID, reg.lingeringPotionID, reg.glassBottleID:
			if stack.ID == "" ||
				stack.ID == "minecraft:potion" ||
				stack.ID == "minecraft:splash_potion" ||
				stack.ID == "minecraft:lingering_potion" ||
				stack.ID == "minecraft:glass_bottle" {
				return true
			}
		}
	}
	switch normalizeBrewingItem(stack.ResolvedID()) {
	case "minecraft:potion", "minecraft:splash_potion", "minecraft:lingering_potion", "minecraft:glass_bottle":
		return true
	default:
		return false
	}
}

// BrewPotion computes the output bottle stack and potion ID when brewing
// bottleStack (having potionType) with ingredient.
func BrewPotion(bottleStack world.ItemStack, potionType string, ingredient world.ItemStack) (world.ItemStack, string, bool) {
	return DefaultBrewingRegistry().Mix(bottleStack, potionType, ingredient)
}
