package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Brewing stand MenuType ID in BuiltInRegistries.MENU (protocol 775 / 26.1.2).
const (
	MenuTypeBrewingStand int32 = 11 // Brewing stand (5 stand slots + 36 player slots)
)

// Brewing stand container slot indices and layout constants.
const (
	BrewingStandSlotBottle0    = 0
	BrewingStandSlotBottle1    = 1
	BrewingStandSlotBottle2    = 2
	BrewingStandSlotIngredient = 3
	BrewingStandSlotFuel       = 4
	BrewingStandSlotCount      = 5
	BrewingStandMenuSlotCount  = 41 // 5 brewing stand + 27 main inventory + 9 hotbar
)

// BrewingStandBlockEntity ContainerData property indices in
// ClientboundContainerSetDataPacket (0x13), matching BrewingStandBlockEntity.dataAccess.
const (
	BrewingDataBrewTime int16 = 0 // remaining brew ticks (400..0)
	BrewingDataFuelUses int16 = 1 // remaining blaze powder fuel charges (0..20)
)

// Vanilla 26.1.2 brewing stand timing, fuel, sound, level event, and particle constants.
const (
	DefaultBrewingTime     int16 = 400 // 20 seconds at 20 TPS
	BlazePowderFuelCharges int16 = 20  // 1 blaze_powder = 20 fuel charges
	MaxBrewingFuelCharges  int16 = 20

	// LevelEventSoundBrewingStand is the vanilla LevelEvent (1035) broadcast in
	// BrewingStandBlockEntity.doBrew when a brewing cycle finishes.
	LevelEventSoundBrewingStand int32 = 1035

	// SoundBrewingStandBrew is the vanilla sound event played when a brewing cycle finishes.
	SoundBrewingStandBrew = "minecraft:block.brewing_stand.brew"

	// ParticleTypeBubbleID ("minecraft:bubble" = 4) and ParticleTypeSmokeID
	// ("minecraft:smoke" = 72) in BuiltInRegistries.PARTICLE_TYPE (protocol 775).
	ParticleTypeBubbleID int32 = 4
	ParticleTypeSmokeID  int32 = 72
)

// Block state IDs for minecraft:brewing_stand in blocks.json (9452..9459).
const (
	brewingStandStateAllTrue  uint16 = 9452 // has_bottle_0=true,  has_bottle_1=true,  has_bottle_2=true
	brewingStandStateAllFalse uint16 = 9459 // has_bottle_0=false, has_bottle_1=false, has_bottle_2=false (default)
)

// IsBrewingStandBlock reports whether state is a minecraft:brewing_stand block.
func IsBrewingStandBlock(state uint16) bool {
	if state >= brewingStandStateAllTrue && state <= brewingStandStateAllFalse {
		return true
	}
	return world.BlockName(state) == "minecraft:brewing_stand"
}

// BrewingStandBlockState returns the block state ID for minecraft:brewing_stand
// with the given has_bottle_0, has_bottle_1, and has_bottle_2 flags.
func BrewingStandBlockState(hasBottle0, hasBottle1, hasBottle2 bool) uint16 {
	var offset uint16
	if hasBottle0 {
		offset |= 4
	}
	if hasBottle1 {
		offset |= 2
	}
	if hasBottle2 {
		offset |= 1
	}
	return brewingStandStateAllFalse - offset
}

// BrewingStandStateBottles extracts the has_bottle_0, has_bottle_1, and
// has_bottle_2 flags from a minecraft:brewing_stand block state ID.
func BrewingStandStateBottles(state uint16) (b0, b1, b2, ok bool) {
	if state < brewingStandStateAllTrue || state > brewingStandStateAllFalse {
		return false, false, false, false
	}
	bits := brewingStandStateAllFalse - state
	return (bits & 4) != 0, (bits & 2) != 0, (bits & 1) != 0, true
}

// EncodeBrewingStandBubbleParticlePacket encodes a ClientboundLevelParticlesPacket
// (0x2f in protocol 775) for the brewing stand's rising bubble/smoke particles.
func EncodeBrewingStandBubbleParticlePacket(x, y, z int, brewTime int16) []byte {
	phase := float64(brewTime%20) / 20.0
	px := float64(x) + 0.4 + 0.2*phase
	py := float64(y) + 0.7 + 0.2*phase
	pz := float64(z) + 0.4 + 0.2*(1.0-phase)

	w := protocol.NewWriter(48)
	w.Bool(false) // overrideLimiter
	w.Bool(false) // alwaysShow
	w.Float64(px)
	w.Float64(py)
	w.Float64(pz)
	w.Float32(0.05) // xDist
	w.Float32(0.08) // yDist
	w.Float32(0.05) // zDist
	w.Float32(0.01) // maxSpeed
	w.Int32(2)      // count
	w.VarInt(ParticleTypeSmokeID)
	return w.Bytes()
}

// --- Hopper WorldlyContainer Rules & Redstone Comparator Signal ---

// BrewingStandSlotsForFace returns the slot indices accessible to a hopper for
// the given face of the brewing stand block ("up" / "top", "down" / "bottom",
// or any horizontal side "north" / "south" / "west" / "east" / "side"),
// matching vanilla BrewingStandBlockEntity.getSlotsForFace:
//   - "up": {3} (ingredient slot)
//   - "down": {0, 1, 2, 3} (3 bottle slots + ingredient slot for leftover glass_bottle)
//   - sides: {4, 0, 1, 2} (fuel slot 4 first, then bottle slots 0..2)
func BrewingStandSlotsForFace(face string) []int {
	switch strings.ToLower(strings.TrimSpace(face)) {
	case "up", "top":
		return []int{BrewingStandSlotIngredient}
	case "down", "bottom":
		return []int{
			BrewingStandSlotBottle0,
			BrewingStandSlotBottle1,
			BrewingStandSlotBottle2,
			BrewingStandSlotIngredient,
		}
	default:
		return []int{
			BrewingStandSlotFuel,
			BrewingStandSlotBottle0,
			BrewingStandSlotBottle1,
			BrewingStandSlotBottle2,
		}
	}
}

// CanPlaceInBrewingSlot reports whether stack can be inserted into slot (0..4)
// of a brewing stand given the current contents of that slot (existing),
// matching BrewingStandBlockEntity.canPlaceItem.
func CanPlaceInBrewingSlot(slot int, stack world.ItemStack, existing world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	switch slot {
	case BrewingStandSlotIngredient:
		if !IsBrewingIngredient(stack) {
			return false
		}
		maxSt := brewingItemMaxStackSize(stack)
		return existing.IsEmpty() || (existing.ResolvedItemID() == stack.ResolvedItemID() && existing.Count < maxSt)
	case BrewingStandSlotFuel:
		if !IsBrewingFuel(stack) {
			return false
		}
		return existing.IsEmpty() || (existing.ResolvedItemID() == stack.ResolvedItemID() && existing.Count < MaxItemStackSize)
	case BrewingStandSlotBottle0, BrewingStandSlotBottle1, BrewingStandSlotBottle2:
		return CanPlaceInBrewingBottleSlot(stack) && existing.IsEmpty()
	default:
		return false
	}
}

// CanTakeFromBrewingSlot reports whether a hopper below a brewing stand can
// extract stack from slot (0..4), matching BrewingStandBlockEntity.canTakeItemThroughFace:
//   - Bottle slots (0..2): any non-empty item can be extracted.
//   - Ingredient slot (3): only a leftover `minecraft:glass_bottle` (left behind
//     after brewing with `minecraft:dragon_breath`) or non-ingredient remainder
//     can be extracted from below.
func CanTakeFromBrewingSlot(slot int, stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	switch slot {
	case BrewingStandSlotBottle0, BrewingStandSlotBottle1, BrewingStandSlotBottle2:
		return true
	case BrewingStandSlotIngredient:
		return normalizeBrewingItem(stack.ResolvedID()) == "minecraft:glass_bottle" || !IsBrewingIngredient(stack)
	default:
		return false
	}
}

func brewingItemMaxStackSize(stack world.ItemStack) int32 {
	if stack.IsEmpty() {
		return MaxItemStackSize
	}
	if IsPotionItem(stack) {
		return 1
	}
	switch normalizeBrewingItem(stack.ResolvedID()) {
	case "minecraft:turtle_helmet":
		return 1
	default:
		return MaxItemStackSize
	}
}

// BrewingStandComparatorSignalFromItems computes the vanilla redstone comparator
// signal (0..15) for the 5 slots of a brewing stand, matching
// AbstractContainerMenu.getRedstoneSignalFromContainer:
//   - 0 when all 5 slots are empty
//   - floor((sum(count_i / maxStack_i) / 5.0) * 14.0) + 1 otherwise
func BrewingStandComparatorSignalFromItems(items [BrewingStandSlotCount]world.ItemStack) int {
	var totalRatio float64
	nonEmpty := false
	for slot, st := range items {
		if st.IsEmpty() || st.Count <= 0 {
			continue
		}
		nonEmpty = true
		maxStack := float64(brewingItemMaxStackSize(st))
		if slot < 3 && maxStack > 1 {
			// Bottle slots only hold 1 bottle at a time in BrewingStandMenu,
			// while potions themselves have maxStackSize == 1.
			maxStack = 1
		}
		ratio := float64(st.Count) / maxStack
		if ratio > 1.0 {
			ratio = 1.0
		}
		totalRatio += ratio
	}
	if !nonEmpty {
		return 0
	}
	sig := int(math.Floor((totalRatio/float64(BrewingStandSlotCount))*14.0)) + 1
	if sig > world.MaxRedstonePower {
		sig = world.MaxRedstonePower
	}
	return sig
}

// BrewingStandComparatorSignal returns the redstone comparator signal (0..15)
// for a BrewingStandBlockEntity.
func BrewingStandComparatorSignal(b BrewingStandBlockEntity) int {
	return BrewingStandComparatorSignalFromItems(b.Items)
}

// BrewingStandComparatorSignalAt returns the redstone comparator signal (0..15)
// for a brewing stand at (x, y, z) in dim.
func (s *Server) BrewingStandComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache != nil && !IsBrewingStandBlock(cache.GetBlock(x, y, z)) {
		return 0
	}
	b, ok := s.BrewingStandAtInDim(normDim, x, y, z)
	if !ok {
		return 0
	}
	return BrewingStandComparatorSignal(b)
}

// --- BrewingStandBlockEntity State & Persistence ---

// BrewingStandBlockEntity represents the persistent and runtime state of a
// minecraft:brewing_stand block entity at (Dimension, X, Y, Z).
type BrewingStandBlockEntity struct {
	ID             string
	Dimension      string
	X              int
	Y              int
	Z              int
	CustomName     string
	CustomNameTag  nbt.Tag
	Lock           string
	LockTag        nbt.Tag
	Items          [BrewingStandSlotCount]world.ItemStack
	SlotComponents [BrewingStandSlotCount]*nbt.Compound
	PotionTypes    [3]string // canonical potion IDs for bottle slots 0..2
	BrewTime       int16     // remaining ticks in current brew (400..0)
	Fuel           int16     // remaining fuel charges (0..20)
	ingredient     string    // item ID of ingredient when brewing started
	lastBrewer     *PlayerSession
}

// Clone returns a deep copy of b.
func (b BrewingStandBlockEntity) Clone() BrewingStandBlockEntity {
	cp := b
	if cp.ID == "" {
		cp.ID = "minecraft:brewing_stand"
	}
	if cp.Dimension == "" {
		cp.Dimension = world.DimensionOverworld
	} else {
		cp.Dimension = world.NormalizeDimension(cp.Dimension)
	}
	cp.CustomNameTag = world.CloneNBTTag(b.CustomNameTag)
	cp.LockTag = world.CloneNBTTag(b.LockTag)
	for i := range b.SlotComponents {
		cp.SlotComponents[i] = world.CloneNBTCompound(b.SlotComponents[i])
	}
	for i := 0; i < 3; i++ {
		if IsPotionItem(cp.Items[i]) {
			cp.PotionTypes[i] = canonicalPotionID(cp.PotionTypes[i])
		} else {
			cp.PotionTypes[i] = ""
		}
	}
	return cp
}

type brewingKey struct {
	dim     string
	x, y, z int
}

func makeBrewingKey(dim string, x, y, z int) brewingKey {
	return brewingKey{
		dim: world.NormalizeDimension(dim),
		x:   x,
		y:   y,
		z:   z,
	}
}

type brewingChunkKey struct {
	dim    string
	cx, cz int32
}

type serverBrewingState struct {
	mu          sync.Mutex
	loadedDisk  bool
	loadedChunk map[brewingChunkKey]bool
	stands      map[brewingKey]*BrewingStandBlockEntity
}

func (s *Server) brewingState() *serverBrewingState {
	if s == nil {
		return &serverBrewingState{
			loadedChunk: make(map[brewingChunkKey]bool),
			stands:      make(map[brewingKey]*BrewingStandBlockEntity),
		}
	}
	return loadOrInitCore(&s.blockEntities.brewingStands, func() *serverBrewingState {
		return &serverBrewingState{
			loadedChunk: make(map[brewingChunkKey]bool),
			stands:      make(map[brewingKey]*BrewingStandBlockEntity),
		}
	})
}

func isBrewingStandBlockEntityID(id string) bool {
	return normalizeBrewingItem(id) == "minecraft:brewing_stand"
}

func (s *Server) getOrCreateBrewingStandInDimLocked(bs *serverBrewingState, dim string, x, y, z int) *BrewingStandBlockEntity {
	s.ensureChunkBrewingLoadedLocked(bs, dim, int32(x>>4), int32(z>>4))
	key := makeBrewingKey(dim, x, y, z)
	b := bs.stands[key]
	if b == nil {
		b = &BrewingStandBlockEntity{
			ID:        "minecraft:brewing_stand",
			Dimension: key.dim,
			X:         x,
			Y:         y,
			Z:         z,
		}
		bs.stands[key] = b
	}
	return b
}

func (s *Server) getOrCreateBrewingStandLocked(bs *serverBrewingState, x, y, z int) *BrewingStandBlockEntity {
	return s.getOrCreateBrewingStandInDimLocked(bs, world.DimensionOverworld, x, y, z)
}

// BrewingStandAtInDim returns a snapshot of the brewing stand block entity at
// (x, y, z) in dim.
func (s *Server) BrewingStandAtInDim(dim string, x, y, z int) (BrewingStandBlockEntity, bool) {
	if s == nil {
		return BrewingStandBlockEntity{}, false
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureChunkBrewingLoadedLocked(bs, normDim, int32(x>>4), int32(z>>4))
	b := bs.stands[makeBrewingKey(normDim, x, y, z)]
	if b == nil {
		bs.mu.Unlock()
		cache := s.DimensionChunks(normDim)
		if cache != nil && IsBrewingStandBlock(cache.GetBlock(x, y, z)) {
			return BrewingStandBlockEntity{
				ID:        "minecraft:brewing_stand",
				Dimension: normDim,
				X:         x,
				Y:         y,
				Z:         z,
			}, true
		}
		return BrewingStandBlockEntity{}, false
	}
	cp := b.Clone()
	bs.mu.Unlock()
	return cp, true
}

// BrewingStandAt returns a snapshot of the brewing stand block entity at (x, y, z)
// in the Overworld.
func (s *Server) BrewingStandAt(x, y, z int) (BrewingStandBlockEntity, bool) {
	return s.BrewingStandAtInDim(world.DimensionOverworld, x, y, z)
}

// SetBrewingStandState replaces or inserts the brewing stand block entity at
// (b.Dimension, b.X, b.Y, b.Z) and persists it.
func (s *Server) SetBrewingStandState(b BrewingStandBlockEntity) {
	if s == nil {
		return
	}
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureBrewingLoadedLocked(bs)
	cp := b.Clone()
	if !cp.Items[BrewingStandSlotIngredient].IsEmpty() {
		cp.ingredient = cp.Items[BrewingStandSlotIngredient].ResolvedID()
	}
	key := makeBrewingKey(cp.Dimension, cp.X, cp.Y, cp.Z)
	bs.stands[key] = &cp
	bs.mu.Unlock()

	s.updateBrewingStandBottleBlockStateInDim(key.dim, cp.X, cp.Y, cp.Z, cp.Items)
	_ = s.SaveBrewingStands()
}

// OnBrewingStandPlacedInDim initializes a brewing stand block entity when a
// brewing stand is placed at (x, y, z) in dim.
func (s *Server) OnBrewingStandPlacedInDim(dim string, x, y, z int, customName string) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	if cache := s.DimensionChunks(normDim); cache != nil && !IsBrewingStandBlock(cache.GetBlock(x, y, z)) {
		cache.SetBlock(x, y, z, BrewingStandBlockState(false, false, false))
	}
	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)
	if customName != "" {
		b.CustomName = customName
	}
	itemsCopy := b.Items
	bs.mu.Unlock()
	s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	_ = s.SaveBrewingStands()
}

// OnBrewingStandPlaced initializes a brewing stand block entity in the Overworld.
func (s *Server) OnBrewingStandPlaced(x, y, z int, customName string) {
	s.OnBrewingStandPlacedInDim(world.DimensionOverworld, x, y, z, customName)
}

// BrewingStandSlotsInDim returns a copy of the 5 slots in the brewing stand at
// (x, y, z) in dim.
func (s *Server) BrewingStandSlotsInDim(dim string, x, y, z int) [BrewingStandSlotCount]world.ItemStack {
	b, ok := s.BrewingStandAtInDim(dim, x, y, z)
	if !ok {
		return [BrewingStandSlotCount]world.ItemStack{}
	}
	return b.Items
}

// BrewingStandSlots returns a copy of the 5 slots in the brewing stand at (x, y, z).
func (s *Server) BrewingStandSlots(x, y, z int) [BrewingStandSlotCount]world.ItemStack {
	return s.BrewingStandSlotsInDim(world.DimensionOverworld, x, y, z)
}

// GetBrewingSlotPotionTypeInDim returns the canonical potion ID of bottle slot
// (0..2) in the brewing stand at (x, y, z) in dim.
func (s *Server) GetBrewingSlotPotionTypeInDim(dim string, x, y, z, slot int) string {
	if s == nil || slot < 0 || slot >= 3 {
		return ""
	}
	b, ok := s.BrewingStandAtInDim(dim, x, y, z)
	if !ok || !IsPotionItem(b.Items[slot]) {
		return ""
	}
	if b.PotionTypes[slot] == "" {
		return PotionWater
	}
	return canonicalPotionID(b.PotionTypes[slot])
}

// GetBrewingSlotPotionType returns the canonical potion ID of bottle slot (0..2)
// in the brewing stand at (x, y, z).
func (s *Server) GetBrewingSlotPotionType(x, y, z, slot int) string {
	return s.GetBrewingSlotPotionTypeInDim(world.DimensionOverworld, x, y, z, slot)
}

// SetBrewingSlotInDim sets slot (0..4) in the brewing stand at (x, y, z) in dim
// along with an optional potionType for bottle slots (0..2).
func (s *Server) SetBrewingSlotInDim(dim string, x, y, z, slot int, stack world.ItemStack, potionType string) bool {
	if s == nil || slot < 0 || slot >= BrewingStandSlotCount {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	var normalized world.ItemStack
	if !stack.IsEmpty() {
		count := stack.Count
		if slot < 3 && count > 1 {
			count = 1
		}
		normalized = world.NewItemStack(stack.ResolvedItemID(), count)
	}

	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)
	b.Items[slot] = normalized
	if slot < 3 {
		if IsPotionItem(normalized) {
			if potionType == "" {
				if b.PotionTypes[slot] == "" {
					b.PotionTypes[slot] = PotionWater
				}
			} else {
				b.PotionTypes[slot] = canonicalPotionID(potionType)
			}
		} else {
			b.PotionTypes[slot] = ""
		}
	} else if slot == BrewingStandSlotIngredient {
		if normalized.IsEmpty() || normalized.ResolvedID() != b.ingredient {
			b.BrewTime = 0
			b.ingredient = normalized.ResolvedID()
		}
	}
	itemsCopy := b.Items
	bs.mu.Unlock()

	s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	_ = s.SaveBrewingStands()
	return true
}

// SetBrewingSlot sets slot (0..4) in the brewing stand at (x, y, z) along with
// an optional potionType for bottle slots (0..2).
func (s *Server) SetBrewingSlot(x, y, z, slot int, stack world.ItemStack, potionType string) bool {
	return s.SetBrewingSlotInDim(world.DimensionOverworld, x, y, z, slot, stack, potionType)
}

func (s *Server) updateBrewingStandBottleBlockStateInDim(dim string, x, y, z int, items [BrewingStandSlotCount]world.ItemStack) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	curState := cache.GetBlock(x, y, z)
	if !IsBrewingStandBlock(curState) {
		cache.UpdateComparatorsAround(x, y, z)
		return
	}
	nextState := BrewingStandBlockState(!items[0].IsEmpty(), !items[1].IsEmpty(), !items[2].IsEmpty())
	if nextState != curState {
		if valid, lightChunks := cache.SetBlockWithLight(x, y, z, nextState); valid {
			s.broadcastBlockAndLightUpdate(x, y, z, nextState, lightChunks)
		} else {
			cache.SetBlock(x, y, z, nextState)
		}
	}
	cache.UpdateComparatorsAround(x, y, z)
}

func (s *Server) updateBrewingStandBottleBlockState(x, y, z int, items [BrewingStandSlotCount]world.ItemStack) {
	s.updateBrewingStandBottleBlockStateInDim(world.DimensionOverworld, x, y, z, items)
}

// DropBrewingStandContentsInDim removes the brewing stand block entity at
// (x, y, z) in dim, closes any open brewing stand screens targeting it, drops
// its non-empty slots as item entities in the world, and updates comparators.
func (s *Server) DropBrewingStandContentsInDim(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureBrewingLoadedLocked(bs)
	key := makeBrewingKey(normDim, x, y, z)
	b := bs.stands[key]
	delete(bs.stands, key)
	bs.mu.Unlock()

	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeBrewingStand &&
			open.BlockX == x && open.BlockY == y && open.BlockZ == z {
			_ = s.CloseContainer(sess, open.ContainerID, true)
		}
	}

	if b != nil {
		for i, st := range b.Items {
			if !st.IsEmpty() {
				entID, _ := s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, st)
				if entID > 0 && i < 3 && IsPotionItem(st) && b.PotionTypes[i] != "" {
					s.AssociateDroppedPotionEntity(entID, b.PotionTypes[i])
				}
			}
		}
		_ = s.SaveBrewingStands()
	}
	if cache := s.DimensionChunks(normDim); cache != nil {
		cache.UpdateComparatorsAround(x, y, z)
	}
}

// DropBrewingStandContents removes the brewing stand block entity at (x, y, z)
// in the Overworld, closes any open brewing stand screens targeting it, and
// drops its non-empty slots as item entities in the world.
func (s *Server) DropBrewingStandContents(x, y, z int) {
	s.DropBrewingStandContentsInDim(world.DimensionOverworld, x, y, z)
}

// --- Hopper Insert & Extract Helpers (Vanilla 26.1.2 WorldlyContainer) ---

// HopperTryInsertIntoBrewingStand attempts to insert 1 item from stack (having
// optional potionType when stack is a potion) into the brewing stand at
// (x, y, z) in dim through fromFace ("up" = ingredient slot 3;
// "north"/"south"/"west"/"east"/"side" = fuel slot 4 or bottle slots 0..2).
// Returns (true, remainingStack) if 1 item was inserted, or (false, stack) otherwise.
func (s *Server) HopperTryInsertIntoBrewingStand(
	dim string,
	x, y, z int,
	fromFace string,
	stack world.ItemStack,
	potionType string,
) (inserted bool, remaining world.ItemStack) {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false, stack
	}
	normDim := world.NormalizeDimension(dim)
	candidateSlots := BrewingStandSlotsForFace(fromFace)
	if len(candidateSlots) == 0 {
		return false, stack
	}

	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)

	targetSlot := -1
	for _, slot := range candidateSlots {
		// Hoppers cannot insert through the bottom face ("down").
		if strings.EqualFold(strings.TrimSpace(fromFace), "down") || strings.EqualFold(strings.TrimSpace(fromFace), "bottom") {
			break
		}
		if CanPlaceInBrewingSlot(slot, stack, b.Items[slot]) {
			targetSlot = slot
			break
		}
	}
	if targetSlot < 0 {
		bs.mu.Unlock()
		return false, stack
	}

	cur := b.Items[targetSlot]
	if cur.IsEmpty() {
		b.Items[targetSlot] = world.NewItemStack(stack.ResolvedItemID(), 1)
	} else {
		b.Items[targetSlot] = world.NewItemStack(cur.ResolvedItemID(), cur.Count+1)
	}
	if targetSlot < 3 {
		if IsPotionItem(b.Items[targetSlot]) {
			if potionType == "" {
				b.PotionTypes[targetSlot] = PotionWater
			} else {
				b.PotionTypes[targetSlot] = canonicalPotionID(potionType)
			}
		} else {
			b.PotionTypes[targetSlot] = ""
		}
	} else if targetSlot == BrewingStandSlotIngredient {
		if b.ingredient == "" {
			b.ingredient = b.Items[targetSlot].ResolvedID()
		}
	}
	itemsCopy := b.Items
	bs.mu.Unlock()

	remCount := stack.Count - 1
	if remCount > 0 {
		remaining = world.NewItemStack(stack.ResolvedItemID(), remCount)
	}
	s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	s.broadcastBrewingStandProgressToViewers(x, y, z, true)
	_ = s.SaveBrewingStands()
	return true, remaining
}

// HopperTryInsertIntoBrewingStandAt attempts to insert 1 item from stack into
// the Overworld brewing stand at (x, y, z) through fromFace.
func (s *Server) HopperTryInsertIntoBrewingStandAt(
	x, y, z int,
	fromFace string,
	stack world.ItemStack,
	potionType string,
) (inserted bool, remaining world.ItemStack) {
	return s.HopperTryInsertIntoBrewingStand(world.DimensionOverworld, x, y, z, fromFace, stack, potionType)
}

// HopperTryExtractFromBrewingStand attempts to extract 1 item from the bottom
// ("down" face: slots 0, 1, 2, 3) of the brewing stand at (x, y, z) in dim.
// Returns the extracted 1-item stack, its canonical potionType (if a potion),
// and true on success.
func (s *Server) HopperTryExtractFromBrewingStand(
	dim string,
	x, y, z int,
) (extracted world.ItemStack, potionType string, ok bool) {
	if s == nil {
		return world.ItemStack{}, "", false
	}
	normDim := world.NormalizeDimension(dim)
	downSlots := BrewingStandSlotsForFace("down")

	bs := s.brewingState()
	bs.mu.Lock()
	s.ensureBrewingLoadedLocked(bs)
	b := bs.stands[makeBrewingKey(normDim, x, y, z)]
	if b == nil {
		bs.mu.Unlock()
		return world.ItemStack{}, "", false
	}

	targetSlot := -1
	for _, slot := range downSlots {
		if CanTakeFromBrewingSlot(slot, b.Items[slot]) {
			targetSlot = slot
			break
		}
	}
	if targetSlot < 0 {
		bs.mu.Unlock()
		return world.ItemStack{}, "", false
	}

	cur := b.Items[targetSlot]
	extracted = world.NewItemStack(cur.ResolvedItemID(), 1)
	if targetSlot < 3 && IsPotionItem(cur) {
		potionType = b.PotionTypes[targetSlot]
		if potionType == "" {
			potionType = PotionWater
		} else {
			potionType = canonicalPotionID(potionType)
		}
	}
	rem := cur.Count - 1
	if rem <= 0 {
		b.Items[targetSlot] = world.ItemStack{}
		if targetSlot < 3 {
			b.PotionTypes[targetSlot] = ""
		} else if targetSlot == BrewingStandSlotIngredient {
			b.ingredient = ""
		}
	} else {
		b.Items[targetSlot] = world.NewItemStack(cur.ResolvedItemID(), rem)
	}
	itemsCopy := b.Items
	bs.mu.Unlock()

	s.updateBrewingStandBottleBlockStateInDim(normDim, x, y, z, itemsCopy)
	s.broadcastBrewingStandProgressToViewers(x, y, z, true)
	_ = s.SaveBrewingStands()
	return extracted, potionType, true
}

// HopperTryExtractFromBrewingStandAt attempts to extract 1 item from the bottom
// of the Overworld brewing stand at (x, y, z).
func (s *Server) HopperTryExtractFromBrewingStandAt(x, y, z int) (extracted world.ItemStack, potionType string, ok bool) {
	return s.HopperTryExtractFromBrewingStand(world.DimensionOverworld, x, y, z)
}
