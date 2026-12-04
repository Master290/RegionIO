// Core hopper block-entity types, state management, block-state helpers,
// slot accessors, comparator signals, redstone locking, tick loop, and item suction.

package server

import (
	"sort"
	"strings"
	"sync"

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
		maxStack := DispenserItemMaxStackSize(st)
		if st.Count < maxStack {
			return false
		}
	}
	return true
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
	bookshelves        map[hopperBlockKey]*ChiseledBookshelfBlockEntity
	crafters           map[hopperBlockKey]*CrafterBlockEntity
	composterPending   map[hopperBlockKey]int // countdown ticks for level 7 -> 8 maturation
	minecartFallback   map[int32]*[HopperBlockSlotCount]world.ItemStack
	minecartEnabled    map[int32]bool
	hookBound          bool
}

var serverHoppers sync.Map // map[*Server]*serverHopperState

func (s *Server) hopperState() *serverHopperState {
	if v, ok := serverHoppers.Load(s); ok {
		hs := v.(*serverHopperState)
		s.ensureHopperMinecartHookBound(hs)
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
	}
	actual, _ := serverHoppers.LoadOrStore(s, hs)
	res := actual.(*serverHopperState)
	s.ensureHopperMinecartHookBound(res)
	return res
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
	hs.mu.Lock()
	if hs.hookBound {
		hs.mu.Unlock()
		return
	}
	hs.hookBound = true
	hs.mu.Unlock()

	s.RegisterHopperMinecartHook(HopperMinecartTransfer)
}

func normalizeHopperDim(dim string) string {
	if strings.TrimSpace(dim) == "" {
		return world.DimensionOverworld
	}
	return world.NormalizeDimension(dim)
}

// --- Hopper Block State Helpers ---

// IsHopperBlock reports whether state is a `minecraft:hopper` block.
func IsHopperBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:hopper"
}

// HopperFacing returns the output `facing` direction of a `minecraft:hopper`
// block state ("down", "north", "south", "west", or "east"). Note that hoppers
// never face "up"; invalid or missing values default to "down".
func HopperFacing(state uint16) string {
	props := world.BlockProperties(state)
	switch strings.ToLower(props["facing"]) {
	case "north", "south", "west", "east":
		return strings.ToLower(props["facing"])
	default:
		return "down"
	}
}

// HopperEnabled reports whether the `enabled` property of a `minecraft:hopper`
// block state is true.
func HopperEnabled(state uint16) bool {
	props := world.BlockProperties(state)
	if v, ok := props["enabled"]; ok {
		return v != "false"
	}
	return true
}

// HopperBlockState returns the block state ID for `minecraft:hopper` with the
// given output facing ("down", "north", "south", "west", "east") and enabled flag.
func HopperBlockState(facing string, enabled bool) uint16 {
	f := strings.ToLower(strings.TrimSpace(facing))
	switch f {
	case "north", "south", "west", "east":
	default:
		f = "down"
	}
	en := "true"
	if !enabled {
		en = "false"
	}
	if st, ok := world.BlockStateIDByProperties("minecraft:hopper", map[string]string{
		"facing":  f,
		"enabled": en,
	}); ok {
		return st
	}
	return 0
}

// HopperPlacementFacing computes the output `facing` property for a newly
// placed `minecraft:hopper` when clicking on `clickedFace` of a target block,
// matching vanilla HopperBlock.getStateForPlacement (opposite of clickedFace,
// or "down" if opposite would be "up").
func HopperPlacementFacing(clickedFace string) string {
	opp := oppositeDropperDirection(clickedFace)
	if opp == "up" {
		return "down"
	}
	switch opp {
	case "north", "south", "west", "east", "down":
		return opp
	default:
		return "down"
	}
}

// --- Hopper Block Entity CRUD & Slot Access ---

func (s *Server) getOrCreateHopperLocked(hs *serverHopperState, dim string, x, y, z int) *HopperBlockEntity {
	normDim := normalizeHopperDim(dim)
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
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

// GetOrCreateHopper returns (or initializes) a snapshot of the HopperBlockEntity
// at (dim, x, y, z).
func (s *Server) GetOrCreateHopper(dim string, x, y, z int) *HopperBlockEntity {
	if s == nil {
		return nil
	}
	normDim := normalizeHopperDim(dim)
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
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
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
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
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(be.X>>4), int32(be.Z>>4))
	cp := be.Clone()
	cp.Dimension = normDim
	hs.hoppers[hopperBlockKey{dim: normDim, x: cp.X, y: cp.Y, z: cp.Z}] = cp
	hs.mu.Unlock()
	_ = s.SaveChunkHoppers(normDim, int32(cp.X>>4), int32(cp.Z>>4))
	s.updateHopperComparatorsAndBroadcast(normDim, cp.X, cp.Y, cp.Z)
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
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
	if stack.IsEmpty() || stack.Count <= 0 {
		be.Slots[slot] = world.ItemStack{}
		be.SlotMeta[slot] = ItemMeta{}
		be.SlotPotions[slot] = ""
		be.SlotShulker[slot] = nil
		be.SlotComponents[slot] = nil
	} else {
		if stack.ItemID <= 0 && stack.ID != "" {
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
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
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

func (s *Server) updateHopperComparatorsAndBroadcast(dim string, x, y, z int) {
	cache := s.BindNoteBlockAndJukeboxRedstone(dim)
	if cache == nil {
		return
	}
	res := cache.UpdateComparatorsAround(x, y, z)
	for _, ch := range res.Changes {
		s.broadcastBlockUpdateInDim(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
	}
}

// --- Hopper Comparator Signal & Redstone Locking ---

// HopperComparatorSignalAt returns the vanilla redstone comparator signal (0..15)
// for a `minecraft:hopper` at (dim, x, y, z), matching
// AbstractContainerMenu.getRedstoneSignalFromContainer over the 5 hopper slots.
func (s *Server) HopperComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeHopperDim(dim)
	if cache := s.DimensionChunks(normDim); cache != nil {
		st := cache.GetBlock(x, y, z)
		if st != world.StateAir && !IsHopperBlock(st) {
			return 0
		}
	}
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	be := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		hs.mu.Unlock()
		return 0
	}
	slots := be.Slots
	hs.mu.Unlock()
	return CalculateContainerComparatorSignal(slots[:])
}

// IsHopperBlockEnabled reports whether the `minecraft:hopper` at (dim, x, y, z)
// is unlocked (its block state `enabled` is true and it is not receiving redstone power).
func (s *Server) IsHopperBlockEnabled(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return true
	}
	state := cache.GetBlock(x, y, z)
	if !IsHopperBlock(state) {
		return false
	}
	if cache.IsBlockPowered(x, y, z) {
		return false
	}
	return HopperEnabled(state)
}

// UpdateHopperRedstone evaluates redstone power at (dim, x, y, z) and updates
// the `enabled` block state property of a `minecraft:hopper` ("false" when
// powered, "true" when unpowered), matching vanilla HopperBlock.checkPoweredState.
func (s *Server) UpdateHopperRedstone(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	if !IsHopperBlock(state) {
		return false
	}
	powered := cache.IsBlockPowered(x, y, z)
	wantEnabled := "true"
	if powered {
		wantEnabled = "false"
	}
	props := world.BlockProperties(state)
	if props["enabled"] == wantEnabled {
		return !powered
	}
	if nextSt, ok := world.WithBlockProperty(state, "enabled", wantEnabled); ok {
		_, res := cache.ApplyBlockWithUpdates(x, y, z, nextSt)
		s.broadcastBlockUpdateInDim(normDim, x, y, z, nextSt)
		for _, ch := range res.Changes {
			s.broadcastBlockUpdateInDim(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
		}
	}
	return !powered
}

// --- Hopper Tick & Item Entity Suction ---

func canFitIntoHopperSlots(
	slots *[HopperBlockSlotCount]world.ItemStack,
	metas *[HopperBlockSlotCount]ItemMeta,
	potions *[HopperBlockSlotCount]string,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
) bool {
	if stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	maxStack := DispenserItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	for i := 0; i < HopperBlockSlotCount; i++ {
		cur := slots[i]
		if cur.IsEmpty() || cur.Count <= 0 {
			return true
		}
		if maxStack > 1 && cur.ResolvedItemID() == itemID && cur.Count < maxStack {
			if (metas == nil || metas[i].IsEmpty()) && meta.IsEmpty() &&
				(potions == nil || potions[i] == "") && potionType == "" {
				return true
			}
		}
	}
	return false
}

func insertOneIntoHopperSlots(
	slots *[HopperBlockSlotCount]world.ItemStack,
	metas *[HopperBlockSlotCount]ItemMeta,
	potions *[HopperBlockSlotCount]string,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
) bool {
	if stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	maxStack := DispenserItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	single := world.NewItemStack(itemID, 1)
	if single.IsEmpty() {
		single = world.NewNamedItemStack(stack.ResolvedID(), 1)
	}

	if maxStack > 1 && meta.IsEmpty() && potionType == "" {
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := slots[i]
			if !cur.IsEmpty() && cur.ResolvedItemID() == itemID && cur.Count < maxStack {
				if (metas == nil || metas[i].IsEmpty()) && (potions == nil || potions[i] == "") {
					slots[i] = world.NewItemStack(itemID, cur.Count+1)
					return true
				}
			}
		}
	}
	for i := 0; i < HopperBlockSlotCount; i++ {
		if slots[i].IsEmpty() || slots[i].Count <= 0 {
			slots[i] = single
			if metas != nil {
				metas[i] = meta.Clone()
			}
			if potions != nil {
				potions[i] = potionType
			}
			return true
		}
	}
	return false
}

// mergeStackIntoHopperSlots merges as many items from stack as will fit into
// the 5 hopper slots (used when sucking up a dropped ItemEntity from the world),
// returning the number of items absorbed.
func mergeStackIntoHopperSlots(
	slots *[HopperBlockSlotCount]world.ItemStack,
	metas *[HopperBlockSlotCount]ItemMeta,
	potions *[HopperBlockSlotCount]string,
	stack world.ItemStack,
) int32 {
	if stack.IsEmpty() || stack.Count <= 0 {
		return 0
	}
	maxStack := DispenserItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	remaining := stack.Count

	if maxStack > 1 {
		for i := 0; i < HopperBlockSlotCount && remaining > 0; i++ {
			cur := slots[i]
			if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= maxStack {
				continue
			}
			if (metas != nil && !metas[i].IsEmpty()) || (potions != nil && potions[i] != "") {
				continue
			}
			space := maxStack - cur.Count
			take := remaining
			if take > space {
				take = space
			}
			slots[i] = world.NewItemStack(itemID, cur.Count+take)
			remaining -= take
		}
	}
	for i := 0; i < HopperBlockSlotCount && remaining > 0; i++ {
		if !slots[i].IsEmpty() && slots[i].Count > 0 {
			continue
		}
		take := remaining
		if take > maxStack {
			take = maxStack
		}
		slots[i] = world.NewItemStack(itemID, take)
		if metas != nil {
			metas[i] = ItemMeta{}
		}
		if potions != nil {
			potions[i] = ""
		}
		remaining -= take
	}
	return stack.Count - remaining
}

// SuckDroppedItemsAboveHopper collects dropped item entities in the hopper
// collection region above (dim, x, y, z) into the hopper at (dim, x, y, z),
// matching vanilla HopperBlockEntity.suckInItems.
func (s *Server) SuckDroppedItemsAboveHopper(dim string, x, y, z int) bool {
	if s == nil || s.entities == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cx, cz := int32(x>>4), int32(z>>4)
	nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
	if len(nearby) == 0 {
		return false
	}

	minX, maxX := float64(x), float64(x+1)
	minY, maxY := float64(y)+0.5, float64(y)+2.05
	minZ, maxZ := float64(z), float64(z+1)

	collectedAny := false
	for i := range nearby {
		cand := &nearby[i]
		if !cand.IsItem() || cand.IsExperienceOrb() || cand.Item.IsEmpty() || cand.EffectiveDimension() != normDim {
			continue
		}
		if cand.X < minX || cand.X > maxX || cand.Y < minY || cand.Y > maxY || cand.Z < minZ || cand.Z > maxZ {
			continue
		}
		live := s.entities.Get(cand.ID)
		if live == nil || live.Item.IsEmpty() || live.Item.Count <= 0 {
			continue
		}

		hs := s.hopperState()
		hs.mu.Lock()
		be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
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
				cp := live.ChunkPos()
				s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities,
					encodeRemoveEntitiesPacket(nil, []int32{live.ID}))
			} else {
				rem := world.NewItemStack(live.Item.ResolvedItemID(), live.Item.Count-added)
				s.entities.Update(live.ID, func(e *world.Entity) {
					e.Item = rem
				})
			}
		}
	}

	if collectedAny {
		s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
		_ = s.SyncHopperViewers(nil, x, y, z)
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
	return s.tickHopperAtInternal(dim, x, y, z, true)
}

func (s *Server) tickHopperAtInternal(dim string, x, y, z int, decrementCooldown bool) bool {
	if s == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	if !IsHopperBlock(state) {
		return false
	}

	// Synchronize redstone enabled state.
	enabled := s.UpdateHopperRedstone(normDim, x, y, z)

	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
	if decrementCooldown && be.TransferCooldown > 0 {
		be.TransferCooldown--
	}
	onCooldown := be.TransferCooldown > 0
	isEmpty := be.IsEmpty()
	isFull := be.IsFull()
	hs.mu.Unlock()

	if onCooldown || !enabled {
		return false
	}

	moved := false

	// 1. Push (ejectItems): push 1 item into the container at (x+dx, y+dy, z+dz).
	if !isEmpty {
		facing := HopperFacing(state)
		dx, dy, dz := DispenserFacingVector(facing)
		tx, ty, tz := x+dx, y+dy, z+dz

		hs.mu.Lock()
		be = s.getOrCreateHopperLocked(hs, normDim, x, y, z)
		slotsCopy := be.Slots
		metasCopy := be.SlotMeta
		potionsCopy := be.SlotPotions
		hs.mu.Unlock()

		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := slotsCopy[i]
			if cur.IsEmpty() || cur.Count <= 0 {
				continue
			}
			single := world.NewItemStack(cur.ResolvedItemID(), 1)
			if single.IsEmpty() {
				single = world.NewNamedItemStack(cur.ResolvedID(), 1)
			}
			if s.TryHopperInsertIntoBlock(normDim, tx, ty, tz, facing, single, metasCopy[i], potionsCopy[i]) {
				hs.mu.Lock()
				be = s.getOrCreateHopperLocked(hs, normDim, x, y, z)
				if be.Slots[i].Count <= 1 {
					be.Slots[i] = world.ItemStack{}
					be.SlotMeta[i] = ItemMeta{}
					be.SlotPotions[i] = ""
					be.SlotShulker[i] = nil
				} else {
					be.Slots[i] = world.NewItemStack(be.Slots[i].ResolvedItemID(), be.Slots[i].Count-1)
				}
				isFull = be.IsFull()
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
				_ = s.SyncHopperViewers(nil, x, y, z)
				moved = true
				break
			}
		}
	}

	// 2. Pull (suckInItems): if not full, pull 1 item from container at (x, y+1, z)
	//    or suck in dropped item entities above.
	if !isFull {
		canAccept := func(st world.ItemStack, m ItemMeta, p string) bool {
			hs.mu.Lock()
			defer hs.mu.Unlock()
			be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
			return canFitIntoHopperSlots(&be.Slots, &be.SlotMeta, &be.SlotPotions, st, m, p)
		}
		pulled, pulledMeta, pulledPotion, hadContainerBlock, ok := s.TryHopperExtractFromBlockAbove(normDim, x, y+1, z, canAccept)
		if ok {
			hs.mu.Lock()
			be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
			insertOneIntoHopperSlots(&be.Slots, &be.SlotMeta, &be.SlotPotions, pulled, pulledMeta, pulledPotion)
			hs.mu.Unlock()
			s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
			_ = s.SyncHopperViewers(nil, x, y, z)
			moved = true
		} else if !hadContainerBlock {
			if s.SuckDroppedItemsAboveHopper(normDim, x, y, z) {
				moved = true
			}
		}
	}

	if moved {
		hs.mu.Lock()
		be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
		be.TransferCooldown = HopperTransferCooldownTicks
		hs.mu.Unlock()
	}
	return moved
}

// TickHoppers advances all tracked hoppers (and pending composter maturations)
// by 1 server tick (20 TPS).
func (s *Server) TickHoppers() int {
	if s == nil {
		return 0
	}
	hs := s.hopperState()

	// 1. Advance any pending composter level 7 -> 8 maturations and decrement
	//    hopper transfer cooldowns before any hopper transfers in this tick.
	var readyComposters []hopperBlockKey
	hs.mu.Lock()
	s.ensureHoppersLoadedLocked(hs)
	for k, rem := range hs.composterPending {
		if rem <= 1 {
			delete(hs.composterPending, k)
			readyComposters = append(readyComposters, k)
		} else {
			hs.composterPending[k] = rem - 1
		}
	}
	keys := make([]hopperBlockKey, 0, len(hs.hoppers))
	for k, be := range hs.hoppers {
		if be != nil && be.TransferCooldown > 0 {
			be.TransferCooldown--
		}
		keys = append(keys, k)
	}
	hs.mu.Unlock()

	for _, ck := range readyComposters {
		if cache := s.BindNoteBlockAndJukeboxRedstone(ck.dim); cache != nil {
			st := cache.GetBlock(ck.x, ck.y, ck.z)
			if world.BlockName(st) == "minecraft:composter" && world.BlockProperties(st)["level"] == "7" {
				if nextSt, ok := world.WithBlockProperty(st, "level", "8"); ok {
					s.setDispenserWorldBlock(ck.dim, cache, ck.x, ck.y, ck.z, nextSt)
				}
			}
		}
	}

	// Sort hopper keys deterministically (top-to-bottom Y, then X, then Z).
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dim != keys[j].dim {
			return keys[i].dim < keys[j].dim
		}
		if keys[i].y != keys[j].y {
			return keys[i].y > keys[j].y
		}
		if keys[i].x != keys[j].x {
			return keys[i].x < keys[j].x
		}
		return keys[i].z < keys[j].z
	})

	movedCount := 0
	for _, k := range keys {
		if s.tickHopperAtInternal(k.dim, k.x, k.y, k.z, false) {
			movedCount++
		}
	}
	return movedCount
}
