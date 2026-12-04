package server

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"regionio/internal/world"
)

// --- Brewing Recipe Registry (Vanilla 26.1.2 PotionBrewing) ---

// BrewingMix represents one potion or container conversion rule.
type BrewingMix struct {
	From    string
	Reagent string
	To      string
}

// BrewingRecipeRegistry holds the vanilla 26.1.2 container and potion brewing mixes.
type BrewingRecipeRegistry struct {
	containerMixes []BrewingMix
	potionMixes    []BrewingMix
	reagents       map[string]bool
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

func normalizeBrewingItem(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		return ""
	}
	if !strings.Contains(name, ":") {
		return "minecraft:" + name
	}
	return name
}

func buildVanillaBrewingRegistry() *BrewingRecipeRegistry {
	reg := &BrewingRecipeRegistry{
		reagents: make(map[string]bool, 24),
	}
	addContainer := func(fromItem, reagent, toItem string) {
		f := normalizeBrewingItem(fromItem)
		r := normalizeBrewingItem(reagent)
		t := normalizeBrewingItem(toItem)
		reg.containerMixes = append(reg.containerMixes, BrewingMix{From: f, Reagent: r, To: t})
		reg.reagents[r] = true
	}
	addPotion := func(fromPotion, reagent, toPotion string) {
		f := canonicalPotionID(fromPotion)
		r := normalizeBrewingItem(reagent)
		t := canonicalPotionID(toPotion)
		reg.potionMixes = append(reg.potionMixes, BrewingMix{From: f, Reagent: r, To: t})
		reg.reagents[r] = true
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

	return reg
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
	if r == nil || stack.IsEmpty() {
		return false
	}
	return r.reagents[normalizeBrewingItem(stack.ResolvedID())]
}

// Mix evaluates brewing a single bottle (bottleStack with potionType) using
// ingredient. It returns the resulting bottle item stack, resulting canonical
// potion type, and true if a valid recipe exists.
func (r *BrewingRecipeRegistry) Mix(bottleStack world.ItemStack, potionType string, ingredient world.ItemStack) (outStack world.ItemStack, outPotion string, ok bool) {
	if r == nil || bottleStack.IsEmpty() || ingredient.IsEmpty() {
		return world.ItemStack{}, "", false
	}
	if !IsPotionItem(bottleStack) {
		return world.ItemStack{}, "", false
	}
	inItem := normalizeBrewingItem(bottleStack.ResolvedID())
	reagent := normalizeBrewingItem(ingredient.ResolvedID())
	inPotion := canonicalPotionID(potionType)

	// 1. Check potion mix first (e.g. water + nether_wart -> awkward).
	for _, pm := range r.potionMixes {
		if pm.From == inPotion && pm.Reagent == reagent {
			return world.NewNamedItemStack(inItem, 1), pm.To, true
		}
	}

	// 2. Check container mix (e.g. potion + gunpowder -> splash_potion).
	for _, cm := range r.containerMixes {
		if cm.From == inItem && cm.Reagent == reagent {
			return world.NewNamedItemStack(cm.To, 1), inPotion, true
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
	return !stack.IsEmpty() && normalizeBrewingItem(stack.ResolvedID()) == "minecraft:blaze_powder"
}

// CanPlaceInBrewingBottleSlot reports whether stack is allowed in one of the
// three bottle slots (0, 1, 2) of a brewing stand, matching
// BrewingStandMenu$PotionSlot.mayPlaceItem.
func CanPlaceInBrewingBottleSlot(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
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

// --- Brewing Tick Logic (Vanilla 26.1.2 BrewingStandBlockEntity.serverTick) ---

// TickBrewingStandAtInDim advances the brewing stand at (x, y, z) in dim by one
// game tick:
//   - Consumes 1 blaze_powder in slot 4 to add 20 fuel charges when fuel == 0.
//   - Starts a 400-tick brew when fuel > 0 and canBrew is true (consuming 1 fuel charge).
//   - Emits periodic bubble/smoke particles while actively brewing.
//   - Decrements BrewTime each tick while canBrew remains valid; on reaching 0,
//     applies the brewing recipe to bottle slots 0..2, consumes 1 ingredient,
//     broadcasts LevelEvent 1035 and block.brewing_stand.brew sound, updates
//     comparators, and triggers minecraft:nether/brew_potion.
func (s *Server) TickBrewingStandAtInDim(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache != nil {
		state := cache.GetBlock(x, y, z)
		if !IsBrewingStandBlock(state) {
			s.DropBrewingStandContentsInDim(normDim, x, y, z)
			return false
		}
	}

	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)
	changed, slotsChanged, brewedPotions, brewer, dropDragonBottle := stepBrewingStandTickLocked(b)
	itemsCopy := b.Items
	curBrewTime := b.BrewTime
	bs.mu.Unlock()

	cx := int32(x >> 4)
	cz := int32(z >> 4)

	if curBrewTime > 0 && curBrewTime%10 == 0 {
		s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelParticlesCB,
			EncodeBrewingStandBubbleParticlePacket(x, y, z, curBrewTime))
	}

	if dropDragonBottle {
		s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, world.NewNamedItemStack("minecraft:glass_bottle", 1))
	}
	if slotsChanged {
		s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	}
	if len(brewedPotions) > 0 {
		// Vanilla BrewingStandBlockEntity.doBrew: level.levelEvent(1035, pos, 0) + sound.
		s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelEventCB,
			EncodeLevelEventPacket(LevelEventSoundBrewingStand, x, y, z, 0, false))
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundBrewingStandBrew, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		s.notifyBrewedPotionAdvancement(brewer, x, y, z, brewedPotions)
	}
	if changed {
		_ = s.SaveBrewingStands()
	}
	if changed || slotsChanged {
		s.broadcastBrewingStandProgressToViewers(x, y, z, slotsChanged)
	}
	return changed
}

// TickBrewingStandAt advances the Overworld brewing stand at (x, y, z) by one game tick.
func (s *Server) TickBrewingStandAt(x, y, z int) bool {
	return s.TickBrewingStandAtInDim(world.DimensionOverworld, x, y, z)
}

// TickBrewingStands advances all tracked brewing stands by one game tick and
// returns the number of stands whose state changed.
func (s *Server) TickBrewingStands() int {
	if s == nil {
		return 0
	}
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureBrewingLoadedLocked(bs)
	keys := make([]brewingKey, 0, len(bs.stands))
	for k := range bs.stands {
		keys = append(keys, k)
	}
	bs.mu.Unlock()

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dim != keys[j].dim {
			return keys[i].dim < keys[j].dim
		}
		if keys[i].y != keys[j].y {
			return keys[i].y < keys[j].y
		}
		if keys[i].z != keys[j].z {
			return keys[i].z < keys[j].z
		}
		return keys[i].x < keys[j].x
	})

	changedCount := 0
	for _, k := range keys {
		if s.TickBrewingStandAtInDim(k.dim, k.x, k.y, k.z) {
			changedCount++
		}
	}
	return changedCount
}

// StartBrewingStandTicker runs a 20 TPS (50ms) background goroutine ticking all
// brewing stands until ctx is cancelled or the server stops, then saves brewing stand state.
func (s *Server) StartBrewingStandTicker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s == nil {
		close(done)
		return done
	}
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	go func() {
		defer close(done)
		select {
		case <-ctxDone:
			if !s.closed.Load() {
				_ = s.SaveBrewingStands()
			}
			return
		case <-stopCh:
			if !s.closed.Load() {
				_ = s.SaveBrewingStands()
			}
			return
		default:
		}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctxDone:
				if !s.closed.Load() {
					_ = s.SaveBrewingStands()
				}
				return
			case <-stopCh:
				if !s.closed.Load() {
					_ = s.SaveBrewingStands()
				}
				return
			case <-ticker.C:
				if s.closed.Load() {
					return
				}
				s.TickBrewingStands()
			}
		}
	}()
	return done
}

func canBrewLocked(b *BrewingStandBlockEntity) bool {
	ing := b.Items[BrewingStandSlotIngredient]
	if ing.IsEmpty() || !IsBrewingIngredient(ing) {
		return false
	}
	reg := DefaultBrewingRegistry()
	for i := 0; i < 3; i++ {
		bottle := b.Items[i]
		if bottle.IsEmpty() {
			continue
		}
		pType := b.PotionTypes[i]
		if pType == "" {
			pType = PotionWater
		}
		if _, _, ok := reg.Mix(bottle, pType, ing); ok {
			return true
		}
	}
	return false
}

func stepBrewingStandTickLocked(b *BrewingStandBlockEntity) (
	changed, slotsChanged bool,
	brewedPotions []string,
	brewer *PlayerSession,
	dropDragonBottle bool,
) {
	// 1. Refill fuel from blaze_powder in slot 4 when fuel == 0.
	fuelStack := b.Items[BrewingStandSlotFuel]
	if b.Fuel <= 0 && IsBrewingFuel(fuelStack) {
		b.Fuel = BlazePowderFuelCharges
		rem := fuelStack.Count - 1
		if rem <= 0 {
			b.Items[BrewingStandSlotFuel] = world.ItemStack{}
		} else {
			b.Items[BrewingStandSlotFuel] = world.NewItemStack(fuelStack.ResolvedItemID(), rem)
		}
		changed = true
		slotsChanged = true
	}

	brewable := canBrewLocked(b)
	isBrewing := b.BrewTime > 0
	ing := b.Items[BrewingStandSlotIngredient]

	if isBrewing {
		b.BrewTime--
		changed = true
		if b.BrewTime == 0 && brewable {
			brewedPotions, dropDragonBottle = performBrewLocked(b)
			brewer = b.lastBrewer
			slotsChanged = true
		} else if !brewable || ing.IsEmpty() || ing.ResolvedID() != b.ingredient {
			b.BrewTime = 0
		}
	} else if brewable && b.Fuel > 0 {
		b.Fuel--
		b.BrewTime = DefaultBrewingTime
		b.ingredient = ing.ResolvedID()
		changed = true
	}

	return changed, slotsChanged, brewedPotions, brewer, dropDragonBottle
}

func performBrewLocked(b *BrewingStandBlockEntity) (brewedPotions []string, dropDragonBottle bool) {
	ing := b.Items[BrewingStandSlotIngredient]
	if ing.IsEmpty() {
		return nil, false
	}
	reg := DefaultBrewingRegistry()
	for i := 0; i < 3; i++ {
		bottle := b.Items[i]
		if bottle.IsEmpty() {
			continue
		}
		pType := b.PotionTypes[i]
		if pType == "" {
			pType = PotionWater
		}
		if outStack, outPotion, ok := reg.Mix(bottle, pType, ing); ok {
			b.Items[i] = outStack
			b.PotionTypes[i] = outPotion
			brewedPotions = append(brewedPotions, outPotion)
		}
	}

	wasDragonBreath := normalizeBrewingItem(ing.ResolvedID()) == "minecraft:dragon_breath"
	rem := ing.Count - 1
	if rem <= 0 {
		if wasDragonBreath {
			b.Items[BrewingStandSlotIngredient] = world.NewNamedItemStack("minecraft:glass_bottle", 1)
		} else {
			b.Items[BrewingStandSlotIngredient] = world.ItemStack{}
		}
	} else {
		b.Items[BrewingStandSlotIngredient] = world.NewItemStack(ing.ResolvedItemID(), rem)
		if wasDragonBreath {
			dropDragonBottle = true
		}
	}
	b.ingredient = b.Items[BrewingStandSlotIngredient].ResolvedID()
	return brewedPotions, dropDragonBottle
}

func (s *Server) notifyBrewedPotionAdvancement(brewer *PlayerSession, bx, by, bz int, potions []string) {
	if s == nil || len(potions) == 0 {
		return
	}
	notified := make(map[*PlayerSession]bool)
	if brewer != nil {
		for _, pID := range potions {
			s.TriggerBrewedPotion(brewer, pID)
		}
		notified[brewer] = true
	}

	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		if notified[sess] {
			continue
		}
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeBrewingStand &&
			open.BlockX == bx && open.BlockY == by && open.BlockZ == bz {
			for _, pID := range potions {
				s.TriggerBrewedPotion(sess, pID)
			}
			notified[sess] = true
		}
	}
}
