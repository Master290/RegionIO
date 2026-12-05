// Core hopper block-entity types, state management, slot CRUD accessors,
// item suction, and 20-TPS tick loop.

package server

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Hopper, Chiseled Bookshelf, and Crafter constants for Minecraft 26.1.2 (protocol 775).
const (
	HopperBlockSlotCount        = 5
	HopperBlockMenuSlotCount    = 41 // 5 hopper slots + 27 main inventory + 9 hotbar
	HopperBlockMenuType         = 16 // minecraft:hopper in BuiltInRegistries.MENU
	HopperTransferCooldownTicks = 8  // 8 game ticks (4 redstone ticks) per transfer

	ChiseledBookshelfSlotCount = 6 // slot_0_occupied .. slot_5_occupied
	CrafterSlotCount           = 9 // 3x3 auto-crafting grid

	LevelEventComposterFill int32 = 1500 // 1500: composter fill particles & sound (data=1 if level increased, 0 otherwise)
)

// HopperBlockEntity represents the server-side state of a `minecraft:hopper`
// block entity at (Dimension, X, Y, Z).
type HopperBlockEntity struct {
	Dimension        string
	X, Y, Z          int
	Slots            [HopperBlockSlotCount]world.ItemStack
	SlotMeta         [HopperBlockSlotCount]ItemMeta
	SlotPotions      [HopperBlockSlotCount]string
	SlotShulker      [HopperBlockSlotCount]*[ChestSlotCount]world.ItemStack
	SlotComponents   [HopperBlockSlotCount]*nbt.Compound
	TransferCooldown int
	CustomName       string
	CustomNameTag    nbt.Tag
	Lock             string
	LockTag          nbt.Tag
	LootTable        string
	LootTableSeed    int64
}

// Clone returns a deep copy of the HopperBlockEntity.
func (be *HopperBlockEntity) Clone() *HopperBlockEntity {
	if be == nil {
		return nil
	}
	cp := *be
	cp.CustomNameTag = world.CloneNBTTag(be.CustomNameTag)
	cp.LockTag = world.CloneNBTTag(be.LockTag)
	for i := 0; i < HopperBlockSlotCount; i++ {
		cp.SlotMeta[i] = be.SlotMeta[i].Clone()
		cp.SlotComponents[i] = world.CloneNBTCompound(be.SlotComponents[i])
		if be.SlotShulker[i] != nil {
			arr := *be.SlotShulker[i]
			cp.SlotShulker[i] = &arr
		}
	}
	return &cp
}

// IsEmpty reports whether all 5 slots of the hopper are empty.
func (be *HopperBlockEntity) IsEmpty() bool {
	if be == nil {
		return true
	}
	for i := 0; i < HopperBlockSlotCount; i++ {
		if !be.Slots[i].IsEmpty() && be.Slots[i].Count > 0 {
			return false
		}
	}
	return true
}

// IsFull reports whether all 5 slots of the hopper are at their maximum stack size.
func (be *HopperBlockEntity) IsFull() bool {
	if be == nil {
		return false
	}
	for i := 0; i < HopperBlockSlotCount; i++ {
		st := be.Slots[i]
		if st.IsEmpty() || st.Count <= 0 {
			return false
		}
		if st.Count < hopperItemMaxStackSize(st) {
			return false
		}
	}
	return true
}

// inspectSlots reports (isEmpty, hasEmpty, isFull) in a single pass over the 5 slots.
func (be *HopperBlockEntity) inspectSlots() (isEmpty, hasEmpty, isFull bool) {
	if be == nil {
		return true, true, false
	}
	isEmpty = true
	isFull = true
	for i := 0; i < HopperBlockSlotCount; i++ {
		st := be.Slots[i]
		if st.IsEmpty() || st.Count <= 0 {
			hasEmpty = true
			isFull = false
			continue
		}
		isEmpty = false
		if isFull && st.Count < hopperItemMaxStackSize(st) {
			isFull = false
		}
	}
	return isEmpty, hasEmpty, isFull
}

// ChiseledBookshelfBlockEntity represents the server-side state of a
// `minecraft:chiseled_bookshelf` at (Dimension, X, Y, Z).
type ChiseledBookshelfBlockEntity struct {
	Dimension          string
	X, Y, Z            int
	Slots              [ChiseledBookshelfSlotCount]world.ItemStack
	SlotMeta           [ChiseledBookshelfSlotCount]ItemMeta
	LastInteractedSlot int // -1 if none, 0..5 after insert/extract (comparator output = LastInteractedSlot + 1)
}

// Clone returns a deep copy of the ChiseledBookshelfBlockEntity.
func (cb *ChiseledBookshelfBlockEntity) Clone() *ChiseledBookshelfBlockEntity {
	if cb == nil {
		return nil
	}
	cp := *cb
	for i := 0; i < ChiseledBookshelfSlotCount; i++ {
		cp.SlotMeta[i] = cb.SlotMeta[i].Clone()
	}
	return &cp
}

// CrafterBlockEntity represents the server-side state of a `minecraft:crafter`
// at (Dimension, X, Y, Z).
type CrafterBlockEntity struct {
	Dimension              string
	X, Y, Z                int
	Slots                  [CrafterSlotCount]world.ItemStack
	SlotMeta               [CrafterSlotCount]ItemMeta
	SlotPotions            [CrafterSlotCount]string
	SlotShulker            [CrafterSlotCount]*[ChestSlotCount]world.ItemStack
	SlotComponents         [CrafterSlotCount]*nbt.Compound
	Disabled               [CrafterSlotCount]bool
	Triggered              bool
	CraftingTicksRemaining int
	CustomName             string
	CustomNameTag          nbt.Tag
	Lock                   string
	LockTag                nbt.Tag
	LootTable              string
	LootTableSeed          int64
}

// Clone returns a deep copy of the CrafterBlockEntity.
func (cr *CrafterBlockEntity) Clone() *CrafterBlockEntity {
	if cr == nil {
		return nil
	}
	cp := *cr
	cp.CustomNameTag = world.CloneNBTTag(cr.CustomNameTag)
	cp.LockTag = world.CloneNBTTag(cr.LockTag)
	for i := 0; i < CrafterSlotCount; i++ {
		cp.SlotMeta[i] = cr.SlotMeta[i].Clone()
		cp.SlotComponents[i] = world.CloneNBTCompound(cr.SlotComponents[i])
		if cr.SlotShulker[i] != nil {
			arr := *cr.SlotShulker[i]
			cp.SlotShulker[i] = &arr
		}
	}
	return &cp
}

type hopperBlockKey struct {
	dim     string
	x, y, z int
}

type hopperChunkKey struct {
	dim    string
	cx, cz int32
}

type serverHopperState struct {
	mu                 sync.Mutex
	loadedStore        bool
	loadedChunk        map[hopperChunkKey]bool
	loadedCrafterStore bool
	loadedCrafterChunk map[hopperChunkKey]bool
	hoppers            map[hopperBlockKey]*HopperBlockEntity
	cachedKeys         []hopperBlockKey // sorted snapshot of hs.hoppers keys
	bookshelves        map[hopperBlockKey]*ChiseledBookshelfBlockEntity
	crafters           map[hopperBlockKey]*CrafterBlockEntity
	composterPending   map[hopperBlockKey]int // countdown ticks for level 7 -> 8 maturation
	minecartFallback   map[int32]*[HopperBlockSlotCount]world.ItemStack
	minecartEnabled    map[int32]bool
	boundCaches        map[string]*world.Cache
	boundOverworld     atomic.Pointer[world.Cache]
	hookBound          atomic.Bool
}

var serverHoppers sync.Map // map[*Server]*serverHopperState

func (s *Server) hopperState() *serverHopperState {
	if v, ok := serverHoppers.Load(s); ok {
		hs := v.(*serverHopperState)
		if !hs.hookBound.Load() {
			s.ensureHopperMinecartHookBound(hs)
		}
		return hs
	}
	hs := &serverHopperState{
		loadedChunk:        make(map[hopperChunkKey]bool),
		loadedCrafterChunk: make(map[hopperChunkKey]bool),
		hoppers:            make(map[hopperBlockKey]*HopperBlockEntity),
		bookshelves:        make(map[hopperBlockKey]*ChiseledBookshelfBlockEntity),
		crafters:           make(map[hopperBlockKey]*CrafterBlockEntity),
		composterPending:   make(map[hopperBlockKey]int),
		minecartFallback:   make(map[int32]*[HopperBlockSlotCount]world.ItemStack),
		minecartEnabled:    make(map[int32]bool),
		boundCaches:        make(map[string]*world.Cache),
	}
	actual, _ := serverHoppers.LoadOrStore(s, hs)
	res := actual.(*serverHopperState)
	if !res.hookBound.Load() {
		s.ensureHopperMinecartHookBound(res)
	}
	return res
}

// hopperRedstoneCache returns the *world.Cache for normDim (already normalized),
// binding NoteBlock/Jukebox/Comparator redstone callbacks at most once per
// (Server, dim, cache) instead of re-allocating closures on every hopper tick.
func (s *Server) hopperRedstoneCache(hs *serverHopperState, normDim string) *world.Cache {
	if s == nil {
		return nil
	}
	if normDim == world.DimensionOverworld && s.chunks != nil {
		if hs.boundOverworld.Load() == s.chunks {
			return s.chunks
		}
		cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
		if cache != nil && cache == s.chunks {
			hs.boundOverworld.Store(cache)
		}
		return cache
	}
	hs.mu.Lock()
	if c := hs.boundCaches[normDim]; c != nil {
		hs.mu.Unlock()
		return c
	}
	hs.mu.Unlock()

	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache != nil {
		hs.mu.Lock()
		if hs.boundCaches == nil {
			hs.boundCaches = make(map[string]*world.Cache)
		}
		hs.boundCaches[normDim] = cache
		hs.mu.Unlock()
	}
	return cache
}

func (s *Server) hasConnectedPlayers() bool {
	if s == nil {
		return false
	}
	s.playersMu.RLock()
	n := len(s.players)
	s.playersMu.RUnlock()
	return n > 0
}

func isHopperBlockEntityID(id string) bool {
	return canonicalResourceName(id) == "minecraft:hopper"
}

func (s *Server) ensureHoppersLoadedLocked(hs *serverHopperState) {
	if hs.loadedStore {
		return
	}
	hs.loadedStore = true
	if store := s.activeFurnaceStore(); store != nil {
		if comps, err := store.LoadAllBlockEntities(isHopperBlockEntityID); err == nil {
			for _, comp := range comps {
				if be, ok := DecodeHopperBlockEntityNBT(comp, world.DimensionOverworld); ok && be != nil {
					key := hopperBlockKey{dim: be.Dimension, x: be.X, y: be.Y, z: be.Z}
					if _, exists := hs.hoppers[key]; !exists {
						hs.hoppers[key] = be
					}
					hs.loadedChunk[hopperChunkKey{dim: be.Dimension, cx: int32(be.X >> 4), cz: int32(be.Z >> 4)}] = true
				}
			}
		}
	}
}

func (s *Server) ensureChunkHoppersLoadedLocked(hs *serverHopperState, dim string, cx, cz int32) {
	s.ensureHoppersLoadedLocked(hs)
	normDim := normalizeHopperDim(dim)
	ck := hopperChunkKey{dim: normDim, cx: cx, cz: cz}
	if hs.loadedChunk[ck] {
		return
	}
	hs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	comps, err := cache.LoadChunkBlockEntities(cx, cz, isHopperBlockEntityID)
	if err != nil {
		return
	}
	for _, comp := range comps {
		if be, ok := DecodeHopperBlockEntityNBT(comp, normDim); ok && be != nil {
			key := hopperBlockKey{dim: normDim, x: be.X, y: be.Y, z: be.Z}
			if _, exists := hs.hoppers[key]; !exists {
				hs.hoppers[key] = be
			}
		}
	}
}

// ensureHopperMinecartHookBound automatically registers HopperMinecartTransfer
// with Agent B's vehicle manager.
func (s *Server) ensureHopperMinecartHookBound(hs *serverHopperState) {
	if s == nil || hs == nil {
		return
	}
	if !hs.hookBound.CompareAndSwap(false, true) {
		return
	}
	s.RegisterHopperMinecartHook(HopperMinecartTransfer)
}

func normalizeHopperDim(dim string) string {
	switch dim {
	case "", world.DimensionOverworld:
		return world.DimensionOverworld
	case world.DimensionNether:
		return world.DimensionNether
	case world.DimensionEnd:
		return world.DimensionEnd
	}
	if strings.TrimSpace(dim) == "" {
		return world.DimensionOverworld
	}
	return world.NormalizeDimension(dim)
}

// --- Hopper Block Entity CRUD & Slot Access ---

func (s *Server) getOrCreateHopperLocked(hs *serverHopperState, dim string, x, y, z int) *HopperBlockEntity {
	return s.getOrCreateHopperLockedNormalized(hs, normalizeHopperDim(dim), x, y, z)
}

func (s *Server) getOrCreateHopperLockedNormalized(hs *serverHopperState, normDim string, x, y, z int) *HopperBlockEntity {
	s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
	be := hs.hoppers[key]
	if be == nil {
		be = &HopperBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
		}
		hs.hoppers[key] = be
	}
	return be
}

func (s *Server) ensureChunkHoppersLoadedNormalizedLocked(hs *serverHopperState, normDim string, cx, cz int32) {
	if !hs.loadedStore {
		s.ensureHoppersLoadedLocked(hs)
	}
	ck := hopperChunkKey{dim: normDim, cx: cx, cz: cz}
	if hs.loadedChunk[ck] {
		return
	}
	hs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	comps, err := cache.LoadChunkBlockEntities(cx, cz, isHopperBlockEntityID)
	if err != nil {
		return
	}
	for _, comp := range comps {
		if be, ok := DecodeHopperBlockEntityNBT(comp, normDim); ok && be != nil {
			key := hopperBlockKey{dim: normDim, x: be.X, y: be.Y, z: be.Z}
			if _, exists := hs.hoppers[key]; !exists {
				hs.hoppers[key] = be
			}
		}
	}
}

// GetOrCreateHopper returns (or initializes) a snapshot of the HopperBlockEntity
// at (dim, x, y, z).
func (s *Server) GetOrCreateHopper(dim string, x, y, z int) *HopperBlockEntity {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	s.hopperRedstoneCache(hs, normDim)
	hs.mu.Lock()
	be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
	cp := be.Clone()
	hs.mu.Unlock()
	return cp
}

// HopperAt returns a snapshot of the HopperBlockEntity at (dim, x, y, z) if present.
func (s *Server) HopperAt(dim string, x, y, z int) (*HopperBlockEntity, bool) {
	if s == nil {
		return nil, false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	be, ok := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	var cp *HopperBlockEntity
	if ok && be != nil {
		cp = be.Clone()
	}
	hs.mu.Unlock()
	return cp, cp != nil
}

// SetHopperState replaces or inserts a HopperBlockEntity at (be.Dimension, be.X, be.Y, be.Z)
// and persists it to the chunk's block_entities list.
func (s *Server) SetHopperState(be *HopperBlockEntity) {
	if s == nil || be == nil {
		return
	}
	normDim := normalizeHopperDim(be.Dimension)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	hs.mu.Lock()
	s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(be.X>>4), int32(be.Z>>4))
	cp := be.Clone()
	cp.Dimension = normDim
	hs.hoppers[hopperBlockKey{dim: normDim, x: cp.X, y: cp.Y, z: cp.Z}] = cp
	hs.mu.Unlock()
	_ = s.SaveChunkHoppers(normDim, int32(cp.X>>4), int32(cp.Z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, cp.X, cp.Y, cp.Z, nil)
}

// HopperSlots returns the 5 item slots of the hopper at (x, y, z) in the Overworld.
func (s *Server) HopperSlots(x, y, z int) [HopperBlockSlotCount]world.ItemStack {
	return s.HopperSlotsInDimension(world.DimensionOverworld, x, y, z)
}

// HopperSlotsInDimension returns a copy of the 5 item slots of the hopper at (dim, x, y, z).
func (s *Server) HopperSlotsInDimension(dim string, x, y, z int) [HopperBlockSlotCount]world.ItemStack {
	if s == nil {
		return [HopperBlockSlotCount]world.ItemStack{}
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	be := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		return [HopperBlockSlotCount]world.ItemStack{}
	}
	return be.Slots
}

// SetHopperSlot sets a single slot (0..4) in the hopper at (x, y, z) in the Overworld.
func (s *Server) SetHopperSlot(x, y, z, slot int, stack world.ItemStack) bool {
	return s.SetHopperSlotInDimension(world.DimensionOverworld, x, y, z, slot, stack)
}

// SetHopperSlotInDimension sets a single slot (0..4) in the hopper at (dim, x, y, z).
func (s *Server) SetHopperSlotInDimension(dim string, x, y, z, slot int, stack world.ItemStack) bool {
	return s.SetHopperSlotWithMeta(dim, x, y, z, slot, stack, ItemMeta{}, "")
}

// SetHopperSlotWithMeta sets a single slot (0..4) in the hopper at (dim, x, y, z)
// along with its ItemMeta and potionType, and updates adjacent comparators.
func (s *Server) SetHopperSlotWithMeta(dim string, x, y, z, slot int, stack world.ItemStack, meta ItemMeta, potionType string) bool {
	if s == nil || slot < 0 || slot >= HopperBlockSlotCount {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	hs.mu.Lock()
	be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
	if stack.IsEmpty() || stack.Count <= 0 {
		be.Slots[slot] = world.ItemStack{}
		be.SlotMeta[slot] = ItemMeta{}
		be.SlotPotions[slot] = ""
		be.SlotShulker[slot] = nil
		be.SlotComponents[slot] = nil
	} else {
		if stack.ItemID > 0 && stack.ID != "" {
			// Already normalized.
		} else if stack.ItemID <= 0 && stack.ID != "" {
			stack = world.NewNamedItemStack(stack.ID, stack.Count)
		} else {
			stack = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
		}
		be.Slots[slot] = stack
		be.SlotMeta[slot] = meta.Clone()
		be.SlotPotions[slot] = potionType
	}
	hs.mu.Unlock()
	s.syncShowcaseChunkInMemory(normDim, x, z)
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
	return true
}

// GetHopperSlotMeta returns the ItemMeta and potionType stored in slot (0..4)
// of the hopper at (dim, x, y, z).
func (s *Server) GetHopperSlotMeta(dim string, x, y, z, slot int) (ItemMeta, string) {
	if s == nil || slot < 0 || slot >= HopperBlockSlotCount {
		return ItemMeta{}, ""
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	be := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		return ItemMeta{}, ""
	}
	return be.SlotMeta[slot].Clone(), be.SlotPotions[slot]
}

// HopperTransferCooldown returns the remaining transfer cooldown ticks (0..8)
// of the hopper at (dim, x, y, z).
func (s *Server) HopperTransferCooldown(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	be := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		return 0
	}
	return be.TransferCooldown
}

// SetHopperTransferCooldown sets the transfer cooldown ticks on the hopper at (dim, x, y, z).
func (s *Server) SetHopperTransferCooldown(dim string, x, y, z, cooldown int) {
	if s == nil {
		return
	}
	if cooldown < 0 {
		cooldown = 0
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
	be.TransferCooldown = cooldown
	hs.mu.Unlock()
}

// SetHopperCustomName sets the custom display name on the hopper at (dim, x, y, z).
func (s *Server) SetHopperCustomName(dim string, x, y, z int, name string) {
	if s == nil {
		return
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
	be.CustomName = name
	hs.mu.Unlock()
}

// RemoveHopper deletes the HopperBlockEntity at (dim, x, y, z) without dropping items.
func (s *Server) RemoveHopper(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	delete(hs.hoppers, hopperBlockKey{dim: normDim, x: x, y: y, z: z})
	hs.mu.Unlock()
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
}

// BreakHopperAndDropItems removes the hopper block entity at (dim, x, y, z),
// drops all non-empty slot contents as item entities in the world, and updates
// adjacent comparators.
func (s *Server) BreakHopperAndDropItems(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
	be := hs.hoppers[key]
	delete(hs.hoppers, key)
	hs.mu.Unlock()

	if be != nil {
		for i := 0; i < HopperBlockSlotCount; i++ {
			st := be.Slots[i]
			if !st.IsEmpty() && st.Count > 0 {
				s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, st)
			}
		}
	}
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
}

// DropHopperContents removes the hopper at (x, y, z) in the Overworld and drops its items.
func (s *Server) DropHopperContents(x, y, z int) {
	s.BreakHopperAndDropItems(world.DimensionOverworld, x, y, z)
}

// DropHopperContentsInDimension removes the hopper at (dim, x, y, z) and drops its items.
func (s *Server) DropHopperContentsInDimension(dim string, x, y, z int) {
	s.BreakHopperAndDropItems(dim, x, y, z)
}

// --- Hopper Tick & Item Entity Suction ---

// SuckDroppedItemsAboveHopper collects dropped item entities in the hopper
// collection region above (dim, x, y, z) into the hopper at (dim, x, y, z),
// matching vanilla HopperBlockEntity.suckInItems.
func (s *Server) SuckDroppedItemsAboveHopper(dim string, x, y, z int) bool {
	if s == nil || s.entities == nil || s.entities.Count() == 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	return s.suckDroppedItemsAboveHopperWithCtx(hs, normDim, cache, x, y, z, nil)
}

func (s *Server) suckDroppedItemsAboveHopperWithCtx(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	x, y, z int,
	ctx *hopperTickContext,
) bool {
	if s == nil || s.entities == nil {
		return false
	}
	minX, maxX := float64(x), float64(x+1)
	minY, maxY := float64(y)+0.5, float64(y)+2.05
	minZ, maxZ := float64(z), float64(z+1)

	var matchBuf [8]int32
	matches := matchBuf[:0]

	if ctx != nil && ctx.entitiesValid {
		if ctx.noEntities {
			return false
		}
		ctx.ensureEntityIndex(s, hs)
		if len(ctx.items) == 0 {
			return false
		}
		bucket := ctx.itemBuckets[hopperXZKey{dim: normDim, x: x, z: z}]
		if len(bucket) == 0 {
			return false
		}
		for _, idx := range bucket {
			it := ctx.items[idx]
			if it.y < minY || it.y > maxY || it.x < minX || it.x > maxX || it.z < minZ || it.z > maxZ {
				continue
			}
			matches = append(matches, it.id)
		}
	} else {
		if s.entities.Count() == 0 {
			return false
		}
		cx, cz := int32(x>>4), int32(z>>4)
		rad := int32(0)
		if (x&15) == 15 || (z&15) == 15 {
			rad = 1
		}
		s.entities.ForEachInChunkRange(cx, cz, rad, func(cand world.Entity) {
			if cand.X < minX || cand.X > maxX || cand.Y < minY || cand.Y > maxY || cand.Z < minZ || cand.Z > maxZ {
				return
			}
			if !cand.IsItem() || cand.IsExperienceOrb() || cand.Item.IsEmpty() || cand.EffectiveDimension() != normDim {
				return
			}
			matches = append(matches, cand.ID)
		})
	}

	if len(matches) == 0 {
		return false
	}

	hasPlayers := s.hasConnectedPlayers()
	if ctx != nil {
		hasPlayers = ctx.hasPlayers
	}

	collectedAny := false
	for _, eid := range matches {
		live := s.entities.Get(eid)
		if live == nil || live.Item.IsEmpty() || live.Item.Count <= 0 {
			continue
		}

		hs.mu.Lock()
		be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
		wasEmpty := be.IsEmpty()
		added := mergeStackIntoHopperSlots(&be.Slots, &be.SlotMeta, &be.SlotPotions, live.Item)
		if added > 0 && wasEmpty && be.TransferCooldown <= 0 {
			be.TransferCooldown = HopperTransferCooldownTicks
		}
		hs.mu.Unlock()

		if added > 0 {
			collectedAny = true
			if added >= live.Item.Count {
				s.entities.Remove(live.ID)
				if hasPlayers {
					cp := live.ChunkPos()
					s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities,
						encodeRemoveEntitiesPacket(nil, []int32{live.ID}))
				}
			} else {
				rem := hopperStackWithCount(live.Item, live.Item.Count-added)
				s.entities.Update(live.ID, func(e *world.Entity) {
					e.Item = rem
				})
			}
		}
	}

	if collectedAny {
		s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
		if hasPlayers {
			_ = s.SyncHopperViewers(nil, x, y, z)
		}
	}
	return collectedAny
}

// TickHopperAt advances the `minecraft:hopper` at (dim, x, y, z) by 1 game tick
// (50ms), matching vanilla 26.1.2 HopperBlockEntity.pushItemsTick / tryMoveItems:
//   - Decrements TransferCooldown by 1.
//   - If TransferCooldown <= 0 and the hopper is enabled (not redstone-locked):
//     1. Attempts to push 1 item out to the container in its `facing` direction.
//     2. If not full, attempts to pull 1 item from a container at (x, y+1, z),
//     or if no container block is above, sucks in dropped item entities above.
//     3. If either push or pull succeeded, sets TransferCooldown = 8.
func (s *Server) TickHopperAt(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	if cache == nil {
		return false
	}
	return s.tickHopperAtWithCtx(hs, normDim, cache, x, y, z, true, nil)
}

func (s *Server) tickHopperAtWithCtx(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	x, y, z int,
	decrementCooldown bool,
	ctx *hopperTickContext,
) bool {
	initHopperLookupTables()
	state := cache.GetBlock(x, y, z)
	if hopperContainerKindTable[state] != hopperKindHopper {
		return false
	}

	hasPlayers := false
	if ctx != nil {
		hasPlayers = ctx.hasPlayers
	} else {
		hasPlayers = s.hasConnectedPlayers()
	}

	// Fast path for bulk 20-TPS ticks (decrementCooldown == false) on hoppers
	// whose block state is currently enabled: if the hopper is empty and has no
	// container block, vehicle container, or dropped item above it, it cannot
	// push, pull, or suck anything this tick, so skip the expensive 18-GetBlock
	// IsBlockPowered scan and target-block lookup.
	if !decrementCooldown && ctx != nil && (hopperBlockMetaTable[state]&hopperMetaEnabledBit) != 0 {
		hs.mu.Lock()
		be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
		if be.TransferCooldown > 0 {
			hs.mu.Unlock()
			return false
		}
		isEmpty, hasEmpty, isFull := be.inspectSlots()
		hs.mu.Unlock()

		if isEmpty {
			aboveState := cache.GetBlock(x, y+1, z)
			aboveKind := hopperContainerKindTable[aboveState]
			if aboveKind == hopperKindNone || aboveKind == hopperKindComparator {
				if ctx.entitiesValid {
					if ctx.noEntities {
						return false
					}
					ctx.ensureEntityIndex(s, hs)
					if len(ctx.vehicles) == 0 && len(ctx.itemBuckets[hopperXZKey{dim: normDim, x: x, z: z}]) == 0 {
						return false
					}
				}
			}
			// Potential pull or suction exists: synchronize redstone before moving items.
			enabled, _ := s.updateHopperRedstoneWithCache(normDim, cache, x, y, z, state, ctx)
			if !enabled {
				return false
			}
			return s.tickHopperPullWithCtx(hs, normDim, cache, x, y, z, aboveState, aboveKind, hasEmpty, isFull, hasPlayers, ctx)
		}
	}

	// Synchronize redstone enabled state.
	enabled, state := s.updateHopperRedstoneWithCache(normDim, cache, x, y, z, state, ctx)
	if !enabled && !decrementCooldown {
		return false
	}

	facingIdx := hopperBlockMetaTable[state] & hopperMetaFacingMask
	vec := hopperFacingVecs[facingIdx]
	tx, ty, tz := x+vec[0], y+vec[1], z+vec[2]

	// Determine target block kind before locking hs.mu so hopper->hopper push
	// can execute in a single hs.mu lock acquisition.
	targetState := cache.GetBlock(tx, ty, tz)
	targetKind := hopperContainerKindTable[targetState]

	hs.mu.Lock()
	be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
	if decrementCooldown && be.TransferCooldown > 0 {
		be.TransferCooldown--
	}
	if be.TransferCooldown > 0 || !enabled {
		hs.mu.Unlock()
		return false
	}
	isEmpty, hasEmpty, isFull := be.inspectSlots()

	moved := false
	pushedToHopper := false

	// Fast path: hopper -> hopper push in a single hs.mu acquisition.
	if !isEmpty && targetKind == hopperKindHopper {
		dst := s.getOrCreateHopperLockedNormalized(hs, normDim, tx, ty, tz)
		dstWasEmpty := dst.IsEmpty()
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := be.Slots[i]
			if cur.IsEmpty() || cur.Count <= 0 {
				continue
			}
			if insertOneIntoHopperSlots(&dst.Slots, &dst.SlotMeta, &dst.SlotPotions, cur, be.SlotMeta[i], be.SlotPotions[i]) {
				if dstWasEmpty && dst.TransferCooldown <= 0 {
					dst.TransferCooldown = HopperTransferCooldownTicks
				}
				if cur.Count <= 1 {
					be.Slots[i] = world.ItemStack{}
					be.SlotMeta[i] = ItemMeta{}
					be.SlotPotions[i] = ""
					be.SlotShulker[i] = nil
				} else {
					be.Slots[i] = hopperStackWithCount(cur, cur.Count-1)
				}
				_, hasEmpty, isFull = be.inspectSlots()
				be.TransferCooldown = HopperTransferCooldownTicks
				moved = true
				pushedToHopper = true
				break
			}
		}
		hs.mu.Unlock()
		if pushedToHopper {
			s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, tx, ty, tz, ctx)
			s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
			if hasPlayers {
				_ = s.SyncHopperViewers(nil, tx, ty, tz)
				_ = s.SyncHopperViewers(nil, x, y, z)
			}
		}
	} else if !isEmpty {
		// Snapshot slots under the same lock for non-hopper push target.
		slotsCopy := be.Slots
		metasCopy := be.SlotMeta
		potionsCopy := be.SlotPotions
		hs.mu.Unlock()

		facing := hopperFacingNames[facingIdx]
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := slotsCopy[i]
			if cur.IsEmpty() || cur.Count <= 0 {
				continue
			}
			single := hopperSingleStack(cur)
			if s.tryHopperInsertIntoBlockWithCache(hs, normDim, cache, tx, ty, tz, targetState, targetKind, facing, single, metasCopy[i], potionsCopy[i], ctx) {
				hs.mu.Lock()
				be = s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
				if be.Slots[i].Count <= 1 {
					be.Slots[i] = world.ItemStack{}
					be.SlotMeta[i] = ItemMeta{}
					be.SlotPotions[i] = ""
					be.SlotShulker[i] = nil
				} else {
					be.Slots[i] = hopperStackWithCount(be.Slots[i], be.Slots[i].Count-1)
				}
				_, hasEmpty, isFull = be.inspectSlots()
				be.TransferCooldown = HopperTransferCooldownTicks
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
				if hasPlayers {
					_ = s.SyncHopperViewers(nil, x, y, z)
				}
				moved = true
				break
			}
		}
	} else {
		hs.mu.Unlock()
	}

	// 2. Pull (suckInItems): if not full, pull 1 item from container at (x, y+1, z)
	//    or suck in dropped item entities above.
	if !isFull {
		aboveState := cache.GetBlock(x, y+1, z)
		aboveKind := hopperContainerKindTable[aboveState]
		if s.tickHopperPullWithCtx(hs, normDim, cache, x, y, z, aboveState, aboveKind, hasEmpty, isFull, hasPlayers, ctx) {
			moved = true
		}
	}

	return moved
}

func (s *Server) tickHopperPullWithCtx(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	x, y, z int,
	aboveState uint16,
	aboveKind uint8,
	hasEmpty, isFull, hasPlayers bool,
	ctx *hopperTickContext,
) bool {
	if isFull {
		return false
	}
	if aboveKind == hopperKindHopper {
		// Fast path: hopper above -> hopper below in a single hs.mu acquisition.
		pulledFromHopper := false
		hs.mu.Lock()
		s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(x>>4), int32(z>>4))
		src := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y + 1, z: z}]
		if src != nil {
			dst := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
			for i := 0; i < HopperBlockSlotCount; i++ {
				cur := src.Slots[i]
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				if insertOneIntoHopperSlots(&dst.Slots, &dst.SlotMeta, &dst.SlotPotions, cur, src.SlotMeta[i], src.SlotPotions[i]) {
					if cur.Count <= 1 {
						src.Slots[i] = world.ItemStack{}
						src.SlotMeta[i] = ItemMeta{}
						src.SlotPotions[i] = ""
						src.SlotShulker[i] = nil
					} else {
						src.Slots[i] = hopperStackWithCount(cur, cur.Count-1)
					}
					dst.TransferCooldown = HopperTransferCooldownTicks
					pulledFromHopper = true
					break
				}
			}
		}
		hs.mu.Unlock()
		if pulledFromHopper {
			s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y+1, z, ctx)
			s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
			if hasPlayers {
				_ = s.SyncHopperViewers(nil, x, y+1, z)
				_ = s.SyncHopperViewers(nil, x, y, z)
			}
		}
		return pulledFromHopper
	}

	var canAccept func(st world.ItemStack, m ItemMeta, p string) bool
	if !hasEmpty {
		canAccept = func(st world.ItemStack, m ItemMeta, p string) bool {
			hs.mu.Lock()
			be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
			ok := canFitIntoHopperSlots(&be.Slots, &be.SlotMeta, &be.SlotPotions, st, m, p)
			hs.mu.Unlock()
			return ok
		}
	}
	pulled, pulledMeta, pulledPotion, hadContainerBlock, ok := s.tryHopperExtractFromBlockAboveWithCache(hs, normDim, cache, x, y+1, z, aboveState, aboveKind, canAccept, ctx)
	if ok {
		hs.mu.Lock()
		be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
		insertOneIntoHopperSlots(&be.Slots, &be.SlotMeta, &be.SlotPotions, pulled, pulledMeta, pulledPotion)
		be.TransferCooldown = HopperTransferCooldownTicks
		hs.mu.Unlock()
		s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
		if hasPlayers {
			_ = s.SyncHopperViewers(nil, x, y, z)
		}
		return true
	}
	if !hadContainerBlock {
		if s.suckDroppedItemsAboveHopperWithCtx(hs, normDim, cache, x, y, z, ctx) {
			hs.mu.Lock()
			be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
			be.TransferCooldown = HopperTransferCooldownTicks
			hs.mu.Unlock()
			return true
		}
	}
	return false
}

func compareHopperBlockKey(a, b hopperBlockKey) int {
	if c := cmp.Compare(a.dim, b.dim); c != 0 {
		return c
	}
	if a.y != b.y {
		if a.y > b.y {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(a.x, b.x); c != 0 {
		return c
	}
	return cmp.Compare(a.z, b.z)
}

// TickHoppers advances all tracked hoppers (and pending composter maturations)
// by 1 server tick (20 TPS).
func (s *Server) TickHoppers() int {
	if s == nil {
		return 0
	}
	initHopperLookupTables()
	hs := s.hopperState()
	ctx := acquireHopperTickContext()
	defer releaseHopperTickContext(ctx)

	// 1. Advance any pending composter level 7 -> 8 maturations and decrement
	//    hopper transfer cooldowns before any hopper transfers in this tick.
	//    Only hoppers whose cooldown reaches 0 can push/pull/suck this tick.
	hs.mu.Lock()
	if !hs.loadedStore {
		s.ensureHoppersLoadedLocked(hs)
	}
	if len(hs.composterPending) > 0 {
		for k, rem := range hs.composterPending {
			if rem <= 1 {
				delete(hs.composterPending, k)
				ctx.readyComposters = append(ctx.readyComposters, k)
			} else {
				hs.composterPending[k] = rem - 1
			}
		}
	}
	// Reuse sorted hs.cachedKeys whenever hs.hoppers matches it (verified O(N)
	// by pigeonhole principle, safe even when hopper_persistence.go mutates hs.hoppers).
	cacheValid := len(hs.cachedKeys) == len(hs.hoppers)
	if cacheValid && len(hs.cachedKeys) > 0 {
		ctx.ptrs = ctx.ptrs[:0]
		for _, k := range hs.cachedKeys {
			be, ok := hs.hoppers[k]
			if !ok {
				cacheValid = false
				break
			}
			ctx.ptrs = append(ctx.ptrs, be)
		}
	}
	if !cacheValid {
		hs.cachedKeys = hs.cachedKeys[:0]
		for k := range hs.hoppers {
			hs.cachedKeys = append(hs.cachedKeys, k)
		}
		if len(hs.cachedKeys) > 1 {
			slices.SortFunc(hs.cachedKeys, compareHopperBlockKey)
		}
		ctx.ptrs = ctx.ptrs[:0]
		for _, k := range hs.cachedKeys {
			ctx.ptrs = append(ctx.ptrs, hs.hoppers[k])
		}
	}
	for i, k := range hs.cachedKeys {
		be := ctx.ptrs[i]
		if be == nil {
			continue
		}
		if be.TransferCooldown > 0 {
			be.TransferCooldown--
			if be.TransferCooldown > 0 {
				continue
			}
		}
		ctx.keys = append(ctx.keys, k)
	}
	clear(ctx.ptrs)
	ctx.ptrs = ctx.ptrs[:0]
	hs.mu.Unlock()

	if len(ctx.keys) == 0 && len(ctx.readyComposters) == 0 {
		return 0
	}

	ctx.hasPlayers = s.hasConnectedPlayers()

	for _, ck := range ctx.readyComposters {
		if cache := s.hopperRedstoneCache(hs, ck.dim); cache != nil {
			st := cache.GetBlock(ck.x, ck.y, ck.z)
			if hopperContainerKindTable[st] == hopperKindComposter && hopperBlockMetaTable[st] == 7 {
				if nextSt := composterStateByLevel[8]; nextSt != 0 {
					s.setDispenserWorldBlock(ck.dim, cache, ck.x, ck.y, ck.z, nextSt)
				}
			}
		}
	}

	if len(ctx.keys) == 0 {
		return 0
	}

	if s.entities == nil || s.entities.Count() == 0 {
		ctx.noEntities = true
	}
	ctx.entitiesValid = true

	movedCount := 0
	var curDim string
	var curCache *world.Cache
	for _, k := range ctx.keys {
		if k.dim != curDim {
			curDim = k.dim
			curCache = s.hopperRedstoneCache(hs, curDim)
		}
		if curCache == nil {
			continue
		}
		if s.tickHopperAtWithCtx(hs, curDim, curCache, k.x, k.y, k.z, false, ctx) {
			movedCount++
		}
	}

	// Flush deduplicated dirty storage/furnace chunks once at the end of the tick.
	for _, ck := range ctx.dirtyStorageChunks {
		_ = s.SaveChunkStorageContainers(ck.dim, ck.cx, ck.cz)
	}
	for _, ck := range ctx.dirtyFurnaceChunks {
		s.persistChunkFurnacesInDim(ck.dim, ck.cx, ck.cz)
	}

	return movedCount
}
