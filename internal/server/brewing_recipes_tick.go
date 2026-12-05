package server

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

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

func normalizeBrewingItem(name string) string {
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
	return canonicalPotionID(id)
}

func buildVanillaBrewingRegistry() *BrewingRecipeRegistry {
	// Ensure all 26.1.2 item IDs are registered before indexing item IDs.
	_ = mustDefaultRecipePack("brewing recipes")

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
		f := canonicalPotionID(fromPotion)
		r := normalizeBrewingItem(reagent)
		t := canonicalPotionID(toPotion)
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

func (r *BrewingRecipeRegistry) resolveReagentName(stack world.ItemStack) (string, bool) {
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

func (r *BrewingRecipeRegistry) isFuelStack(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if r != nil && r.blazePowderItemID > 0 && stack.ItemID == r.blazePowderItemID &&
		(stack.ID == "" || stack.ID == "minecraft:blaze_powder") {
		return true
	}
	return normalizeBrewingItem(stack.ResolvedID()) == "minecraft:blaze_powder"
}

func (r *BrewingRecipeRegistry) isDragonBreathStack(stack world.ItemStack) bool {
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
	_, ok := r.resolveReagentName(stack)
	return ok
}

func (r *BrewingRecipeRegistry) canMixWithReagent(bottleStack world.ItemStack, potionType, reagent string) bool {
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
	reagent, isReagent := r.resolveReagentName(ingredient)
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
	return DefaultBrewingRegistry().isFuelStack(stack)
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

// --- Brewing Tick Context Pool & Fast Viewer Helpers ---

type brewingParticleEvent struct {
	dim      string
	x, y, z  int
	brewTime int16
}

type brewingBottleUpdate struct {
	dim     string
	x, y, z int
	items   [BrewingStandSlotCount]world.ItemStack
}

type brewingCompleteEvent struct {
	dim       string
	x, y, z   int
	potions   [3]string
	numPotion int
	brewer    *PlayerSession
}

type brewingViewerEvent struct {
	dim          string
	x, y, z      int
	slotsChanged bool
	brewTime     int16
	fuel         int16
}

type activeBrewingViewer struct {
	sess        *PlayerSession
	containerID int32
	x, y, z     int
}

func compareBrewingCoords(dimA string, xA, yA, zA int, dimB string, xB, yB, zB int) int {
	if c := cmp.Compare(dimA, dimB); c != 0 {
		return c
	}
	if c := cmp.Compare(yA, yB); c != 0 {
		return c
	}
	if c := cmp.Compare(zA, zB); c != 0 {
		return c
	}
	return cmp.Compare(xA, xB)
}

type brewingTickContext struct {
	removed       []brewingKey
	particles     []brewingParticleEvent
	dragonDrops   []brewingKey
	bottleUpdates []brewingBottleUpdate
	completions   []brewingCompleteEvent
	viewerUpdates []brewingViewerEvent
	sessions      []*PlayerSession
	activeViewers []activeBrewingViewer
}

func (ctx *brewingTickContext) reset() {
	ctx.removed = ctx.removed[:0]
	ctx.particles = ctx.particles[:0]
	ctx.dragonDrops = ctx.dragonDrops[:0]
	ctx.bottleUpdates = ctx.bottleUpdates[:0]
	clear(ctx.completions)
	ctx.completions = ctx.completions[:0]
	ctx.viewerUpdates = ctx.viewerUpdates[:0]
	clear(ctx.sessions)
	ctx.sessions = ctx.sessions[:0]
	clear(ctx.activeViewers)
	ctx.activeViewers = ctx.activeViewers[:0]
}

var brewingTickCtxPool = sync.Pool{
	New: func() any {
		return &brewingTickContext{}
	},
}

func acquireBrewingTickContext() *brewingTickContext {
	ctx := brewingTickCtxPool.Get().(*brewingTickContext)
	ctx.reset()
	return ctx
}

func releaseBrewingTickContext(ctx *brewingTickContext) {
	if ctx == nil {
		return
	}
	ctx.reset()
	brewingTickCtxPool.Put(ctx)
}

func openBrewingStandForSession(sess *PlayerSession) (containerID int32, bx, by, bz int, ok bool) {
	if sess == nil {
		return 0, 0, 0, 0, false
	}
	v, loaded := playerContainers.Load(sess)
	if !loaded {
		return 0, 0, 0, 0, false
	}
	tr := v.(*playerContainerTracker)
	tr.mu.Lock()
	open := tr.open
	if open != nil && open.MenuType == MenuTypeBrewingStand {
		containerID = open.ContainerID
		bx, by, bz = open.BlockX, open.BlockY, open.BlockZ
		ok = true
	}
	tr.mu.Unlock()
	return containerID, bx, by, bz, ok
}

func sendBrewingStandDataPropertyValues(session *PlayerSession, containerID int32, brewTime, fuel int16) error {
	if session == nil || session.send == nil {
		return nil
	}
	if containerID >= 0 && containerID < 128 {
		cid := byte(containerID)
		buf := make([]byte, 10)
		buf[0] = cid
		buf[1] = byte(uint16(BrewingDataBrewTime) >> 8)
		buf[2] = byte(uint16(BrewingDataBrewTime))
		buf[3] = byte(uint16(brewTime) >> 8)
		buf[4] = byte(uint16(brewTime))
		buf[5] = cid
		buf[6] = byte(uint16(BrewingDataFuelUses) >> 8)
		buf[7] = byte(uint16(BrewingDataFuelUses))
		buf[8] = byte(uint16(fuel) >> 8)
		buf[9] = byte(uint16(fuel))
		if err := session.send(protocol.PlayContainerSetData, buf[0:5]); err != nil {
			return err
		}
		return session.send(protocol.PlayContainerSetData, buf[5:10])
	}
	if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BrewingDataBrewTime, brewTime)); err != nil {
		return err
	}
	return session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BrewingDataFuelUses, fuel))
}

func (s *Server) broadcastBrewingStandProgressValuesToViewers(bx, by, bz int, slotsChanged bool, brewTime, fuel int16) {
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		cid, vx, vy, vz, ok := openBrewingStandForSession(sess)
		if !ok || vx != bx || vy != by || vz != bz {
			continue
		}
		if slotsChanged {
			_ = s.syncOpenBrewingStand(sess)
		} else {
			_ = sendBrewingStandDataPropertyValues(sess, cid, brewTime, fuel)
		}
	}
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
	normDim := fastNormalizeDim(dim)
	cache := s.fastDimensionChunks(normDim)
	if cache != nil {
		state := cache.GetBlock(x, y, z)
		if !IsBrewingStandBlock(state) {
			s.DropBrewingStandContentsInDim(normDim, x, y, z)
			return false
		}
	}

	reg := DefaultBrewingRegistry()
	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)
	changed, slotsChanged, brewedArr, numBrewed, brewer, dropDragonBottle := stepBrewingStandTickFastLocked(b, reg)
	var itemsCopy [BrewingStandSlotCount]world.ItemStack
	if slotsChanged {
		itemsCopy = b.Items
	}
	curBrewTime := b.BrewTime
	curFuel := b.Fuel
	bs.mu.Unlock()

	if !changed && !slotsChanged && !(curBrewTime > 0 && curBrewTime%10 == 0) {
		return false
	}

	hasPlayers := s.hasConnectedPlayers()
	cx := int32(x >> 4)
	cz := int32(z >> 4)

	if hasPlayers && curBrewTime > 0 && curBrewTime%10 == 0 {
		s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelParticlesCB,
			EncodeBrewingStandBubbleParticlePacket(x, y, z, curBrewTime))
	}

	if dropDragonBottle {
		s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, reg.glassBottleStack)
	}
	if slotsChanged {
		s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	}
	if numBrewed > 0 {
		// Vanilla BrewingStandBlockEntity.doBrew: level.levelEvent(1035, pos, 0) + sound.
		if hasPlayers {
			s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelEventCB,
				EncodeLevelEventPacket(LevelEventSoundBrewingStand, x, y, z, 0, false))
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundBrewingStandBrew, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		}
		s.notifyBrewedPotionAdvancement(brewer, x, y, z, brewedArr[:numBrewed])
	}
	if slotsChanged && (s.cfg.WorldDir != "" || (cache != nil && cache.Store() != nil)) {
		_ = s.SaveBrewingStands()
	}
	if hasPlayers && (changed || slotsChanged) {
		s.broadcastBrewingStandProgressValuesToViewers(x, y, z, slotsChanged, curBrewTime, curFuel)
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
	reg := DefaultBrewingRegistry()
	bs := s.brewingState()
	ctx := acquireBrewingTickContext()
	defer releaseBrewingTickContext(ctx)

	bs.mu.Lock()
	if !bs.loadedDisk {
		s.ensureBrewingLoadedLocked(bs)
	}
	if len(bs.stands) == 0 {
		bs.mu.Unlock()
		return 0
	}

	changedCount := 0
	anySlotsChanged := false
	hasBackingStore := s.cfg.WorldDir != ""
	lastDim := ""
	var lastCache *world.Cache

	for k, b := range bs.stands {
		if b == nil {
			continue
		}
		if k.dim != lastDim {
			lastDim = k.dim
			lastCache = s.fastDimensionChunks(lastDim)
		}
		if lastCache != nil {
			if !IsBrewingStandBlock(lastCache.GetBlock(k.x, k.y, k.z)) {
				ctx.removed = append(ctx.removed, k)
				continue
			}
		}
		// Fast idle check: no active brew, no fuel refill needed, and either no fuel or no ingredient.
		if b.BrewTime == 0 {
			needsFuel := b.Fuel <= 0 && reg.isFuelStack(b.Items[BrewingStandSlotFuel])
			if !needsFuel && (b.Fuel <= 0 || b.Items[BrewingStandSlotIngredient].IsEmpty()) {
				continue
			}
		}

		changed, slotsChanged, brewedArr, numBrewed, brewer, dropDragonBottle := stepBrewingStandTickFastLocked(b, reg)
		if changed {
			changedCount++
		}
		if b.BrewTime > 0 && b.BrewTime%10 == 0 {
			ctx.particles = append(ctx.particles, brewingParticleEvent{
				dim:      k.dim,
				x:        k.x,
				y:        k.y,
				z:        k.z,
				brewTime: b.BrewTime,
			})
		}
		if dropDragonBottle {
			ctx.dragonDrops = append(ctx.dragonDrops, k)
		}
		if slotsChanged {
			anySlotsChanged = true
			if !hasBackingStore && lastCache != nil && lastCache.Store() != nil {
				hasBackingStore = true
			}
			ctx.bottleUpdates = append(ctx.bottleUpdates, brewingBottleUpdate{
				dim:   k.dim,
				x:     k.x,
				y:     k.y,
				z:     k.z,
				items: b.Items,
			})
		}
		if numBrewed > 0 {
			ctx.completions = append(ctx.completions, brewingCompleteEvent{
				dim:       k.dim,
				x:         k.x,
				y:         k.y,
				z:         k.z,
				potions:   brewedArr,
				numPotion: numBrewed,
				brewer:    brewer,
			})
		}
		if changed || slotsChanged {
			ctx.viewerUpdates = append(ctx.viewerUpdates, brewingViewerEvent{
				dim:          k.dim,
				x:            k.x,
				y:            k.y,
				z:            k.z,
				slotsChanged: slotsChanged,
				brewTime:     b.BrewTime,
				fuel:         b.Fuel,
			})
		}
	}
	bs.mu.Unlock()

	if len(ctx.removed) == 0 && len(ctx.particles) == 0 && len(ctx.dragonDrops) == 0 &&
		len(ctx.bottleUpdates) == 0 && len(ctx.completions) == 0 && len(ctx.viewerUpdates) == 0 {
		return changedCount
	}

	if len(ctx.removed) > 1 {
		slices.SortFunc(ctx.removed, func(a, b brewingKey) int {
			return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
		})
	}
	for _, k := range ctx.removed {
		s.DropBrewingStandContentsInDim(k.dim, k.x, k.y, k.z)
	}

	hasPlayers := false
	if len(ctx.particles) > 0 || len(ctx.completions) > 0 || len(ctx.viewerUpdates) > 0 {
		hasPlayers = s.hasConnectedPlayers()
	}

	if hasPlayers && len(ctx.particles) > 0 {
		if len(ctx.particles) > 1 {
			slices.SortFunc(ctx.particles, func(a, b brewingParticleEvent) int {
				return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
			})
		}
		for _, p := range ctx.particles {
			s.BroadcastDimensionChunk(p.dim, int32(p.x>>4), int32(p.z>>4), PlayLevelParticlesCB,
				EncodeBrewingStandBubbleParticlePacket(p.x, p.y, p.z, p.brewTime))
		}
	}

	if len(ctx.dragonDrops) > 1 {
		slices.SortFunc(ctx.dragonDrops, func(a, b brewingKey) int {
			return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
		})
	}
	for _, k := range ctx.dragonDrops {
		s.SpawnItemEntityInDimension(k.dim, float64(k.x)+0.5, float64(k.y)+0.25, float64(k.z)+0.5, reg.glassBottleStack)
	}

	if len(ctx.bottleUpdates) > 1 {
		slices.SortFunc(ctx.bottleUpdates, func(a, b brewingBottleUpdate) int {
			return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
		})
	}
	for _, u := range ctx.bottleUpdates {
		s.updateBrewingStandBottleBlockStateInDim(u.dim, u.x, u.y, u.z, u.items)
	}

	if len(ctx.completions) > 1 {
		slices.SortFunc(ctx.completions, func(a, b brewingCompleteEvent) int {
			return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
		})
	}
	for i := range ctx.completions {
		c := &ctx.completions[i]
		if hasPlayers {
			cx := int32(c.x >> 4)
			cz := int32(c.z >> 4)
			s.BroadcastDimensionChunk(c.dim, cx, cz, PlayLevelEventCB,
				EncodeLevelEventPacket(LevelEventSoundBrewingStand, c.x, c.y, c.z, 0, false))
			s.BroadcastDimensionChunk(c.dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundBrewingStandBrew, SoundSourceBlocks, float64(c.x)+0.5, float64(c.y)+0.5, float64(c.z)+0.5, 1.0, 1.0, 0))
		}
		s.notifyBrewedPotionAdvancement(c.brewer, c.x, c.y, c.z, c.potions[:c.numPotion])
	}

	if anySlotsChanged && hasBackingStore {
		_ = s.SaveBrewingStands()
	}

	if hasPlayers && len(ctx.viewerUpdates) > 0 {
		s.playersMu.RLock()
		for _, sess := range s.players {
			ctx.sessions = append(ctx.sessions, sess)
		}
		s.playersMu.RUnlock()

		for _, sess := range ctx.sessions {
			if cid, vx, vy, vz, ok := openBrewingStandForSession(sess); ok {
				ctx.activeViewers = append(ctx.activeViewers, activeBrewingViewer{
					sess:        sess,
					containerID: cid,
					x:           vx,
					y:           vy,
					z:           vz,
				})
			}
		}
		if len(ctx.activeViewers) > 0 {
			if len(ctx.viewerUpdates) > 1 {
				slices.SortFunc(ctx.viewerUpdates, func(a, b brewingViewerEvent) int {
					return compareBrewingCoords(a.dim, a.x, a.y, a.z, b.dim, b.x, b.y, b.z)
				})
			}
			for _, vu := range ctx.viewerUpdates {
				for _, av := range ctx.activeViewers {
					if av.x != vu.x || av.y != vu.y || av.z != vu.z {
						continue
					}
					if vu.slotsChanged {
						_ = s.syncOpenBrewingStand(av.sess)
					} else {
						_ = sendBrewingStandDataPropertyValues(av.sess, av.containerID, vu.brewTime, vu.fuel)
					}
				}
			}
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

func canBrewFastLocked(b *BrewingStandBlockEntity, reg *BrewingRecipeRegistry) (reagent string, ok bool) {
	ing := b.Items[BrewingStandSlotIngredient]
	if ing.IsEmpty() {
		return "", false
	}
	reagent, isReagent := reg.resolveReagentName(ing)
	if !isReagent {
		return "", false
	}
	for i := 0; i < 3; i++ {
		bottle := b.Items[i]
		if bottle.IsEmpty() {
			continue
		}
		pType := b.PotionTypes[i]
		if pType == "" {
			pType = PotionWater
		}
		if reg.canMixWithReagent(bottle, pType, reagent) {
			return reagent, true
		}
	}
	return reagent, false
}

func canBrewLocked(b *BrewingStandBlockEntity) bool {
	_, ok := canBrewFastLocked(b, DefaultBrewingRegistry())
	return ok
}

func stepBrewingStandTickFastLocked(b *BrewingStandBlockEntity, reg *BrewingRecipeRegistry) (
	changed, slotsChanged bool,
	brewedPotions [3]string,
	numBrewed int,
	brewer *PlayerSession,
	dropDragonBottle bool,
) {
	// 1. Refill fuel from blaze_powder in slot 4 when fuel == 0.
	fuelStack := b.Items[BrewingStandSlotFuel]
	if b.Fuel <= 0 && reg.isFuelStack(fuelStack) {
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

	reagent, brewable := canBrewFastLocked(b, reg)
	isBrewing := b.BrewTime > 0
	ing := b.Items[BrewingStandSlotIngredient]

	if isBrewing {
		b.BrewTime--
		changed = true
		if b.BrewTime == 0 && brewable {
			brewedPotions, numBrewed, dropDragonBottle = performBrewFastLocked(b, reg)
			brewer = b.lastBrewer
			slotsChanged = true
		} else if !brewable || ing.IsEmpty() || reagent != b.ingredient && ing.ResolvedID() != b.ingredient {
			b.BrewTime = 0
		}
	} else if brewable && b.Fuel > 0 {
		b.Fuel--
		b.BrewTime = DefaultBrewingTime
		if reagent != "" {
			b.ingredient = reagent
		} else {
			b.ingredient = ing.ResolvedID()
		}
		changed = true
	}

	return changed, slotsChanged, brewedPotions, numBrewed, brewer, dropDragonBottle
}

func stepBrewingStandTickLocked(b *BrewingStandBlockEntity) (
	changed, slotsChanged bool,
	brewedPotions []string,
	brewer *PlayerSession,
	dropDragonBottle bool,
) {
	var arr [3]string
	var n int
	changed, slotsChanged, arr, n, brewer, dropDragonBottle = stepBrewingStandTickFastLocked(b, DefaultBrewingRegistry())
	if n > 0 {
		brewedPotions = append([]string(nil), arr[:n]...)
	}
	return changed, slotsChanged, brewedPotions, brewer, dropDragonBottle
}

func performBrewFastLocked(b *BrewingStandBlockEntity, reg *BrewingRecipeRegistry) (brewedPotions [3]string, numBrewed int, dropDragonBottle bool) {
	ing := b.Items[BrewingStandSlotIngredient]
	if ing.IsEmpty() {
		return brewedPotions, 0, false
	}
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
			brewedPotions[numBrewed] = outPotion
			numBrewed++
		}
	}

	wasDragonBreath := reg.isDragonBreathStack(ing)
	rem := ing.Count - 1
	if rem <= 0 {
		if wasDragonBreath {
			b.Items[BrewingStandSlotIngredient] = reg.glassBottleStack
			b.ingredient = "minecraft:glass_bottle"
		} else {
			b.Items[BrewingStandSlotIngredient] = world.ItemStack{}
			b.ingredient = "minecraft:air"
		}
	} else {
		nextIng := world.NewItemStack(ing.ResolvedItemID(), rem)
		b.Items[BrewingStandSlotIngredient] = nextIng
		if name, ok := reg.resolveReagentName(nextIng); ok {
			b.ingredient = name
		} else {
			b.ingredient = nextIng.ResolvedID()
		}
		if wasDragonBreath {
			dropDragonBottle = true
		}
	}
	return brewedPotions, numBrewed, dropDragonBottle
}

func performBrewLocked(b *BrewingStandBlockEntity) (brewedPotions []string, dropDragonBottle bool) {
	arr, n, drop := performBrewFastLocked(b, DefaultBrewingRegistry())
	if n > 0 {
		brewedPotions = append([]string(nil), arr[:n]...)
	}
	return brewedPotions, drop
}

func (s *Server) notifyBrewedPotionAdvancement(brewer *PlayerSession, bx, by, bz int, potions []string) {
	if s == nil || len(potions) == 0 {
		return
	}
	var notified [8]*PlayerSession
	notifiedCount := 0
	var notifiedOverflow map[*PlayerSession]bool
	markNotified := func(sess *PlayerSession) bool {
		for i := 0; i < notifiedCount; i++ {
			if notified[i] == sess {
				return false
			}
		}
		if notifiedOverflow != nil && notifiedOverflow[sess] {
			return false
		}
		if notifiedCount < len(notified) {
			notified[notifiedCount] = sess
			notifiedCount++
		} else {
			if notifiedOverflow == nil {
				notifiedOverflow = make(map[*PlayerSession]bool, 8)
			}
			notifiedOverflow[sess] = true
		}
		return true
	}

	if brewer != nil && markNotified(brewer) {
		for _, pID := range potions {
			s.TriggerBrewedPotion(brewer, pID)
		}
	}

	if !s.hasConnectedPlayers() {
		return
	}
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		_, vx, vy, vz, ok := openBrewingStandForSession(sess)
		if !ok || vx != bx || vy != by || vz != bz {
			continue
		}
		if markNotified(sess) {
			for _, pID := range potions {
				s.TriggerBrewedPotion(sess, pID)
			}
		}
	}
}
