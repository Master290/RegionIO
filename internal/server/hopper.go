// Core hopper block-entity types, state management, block-state helpers,
// slot accessors, comparator signals, redstone locking, tick loop, and item suction.

package server

import (
	"cmp"
	"math"
	"slices"
	"strconv"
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

// --- Static Block State & Item Stack Lookup Tables (Zero-Alloc Hot Path) ---

const (
	hopperKindNone uint8 = iota
	hopperKindHopper
	hopperKindChest
	hopperKindBarrel
	hopperKindFurnace
	hopperKindBrewingStand
	hopperKindShulkerBox
	hopperKindJukebox
	hopperKindComposter
	hopperKindChiseledBookshelf
	hopperKindCrafter
	hopperKindDecoratedPot
	hopperKindDispenserDropper
	hopperKindComparator
)

const (
	hopperFacingDown uint8 = iota
	hopperFacingNorth
	hopperFacingSouth
	hopperFacingWest
	hopperFacingEast
)

const (
	hopperMetaFacingMask uint8 = 0x07
	hopperMetaEnabledBit uint8 = 0x08

	chestMetaTypeMask    uint8 = 0x03 // 0=single, 1=left, 2=right
	chestMetaTypeSingle  uint8 = 0
	chestMetaTypeLeft    uint8 = 1
	chestMetaTypeRight   uint8 = 2
	chestMetaFacingShift uint8 = 2
	chestMetaFacingMask  uint8 = 0x03 // 0=north, 1=south, 2=west, 3=east
	chestMetaFamilyShift uint8 = 4
	chestMetaFamilyMask  uint8 = 0x03 // 0=chest, 1=trapped_chest, 2=copper_chest
)

var (
	hopperFacingNames = [5]string{"down", "north", "south", "west", "east"}
	hopperFacingVecs  = [5][3]int{
		{0, -1, 0}, // down
		{0, 0, -1}, // north
		{0, 0, 1},  // south
		{-1, 0, 0}, // west
		{1, 0, 0},  // east
	}

	hopperLookupOnce           sync.Once
	hopperContainerKindTable   [65536]uint8
	hopperBlockMetaTable       [65536]uint8
	hopperStateByFacingEnabled [5][2]uint16
	composterStateByLevel      [9]uint16
	hopperBucketItemID         int32
	hopperBoneMealItemID       int32

	hopperMaxStackByItemID [4096]atomic.Int32
)

func initHopperLookupTables() {
	hopperLookupOnce.Do(func() {
		for id := 0; id < 65536; id++ {
			st := uint16(id)
			name := world.BlockName(st)
			if name == "" {
				continue
			}
			switch name {
			case "minecraft:hopper":
				hopperContainerKindTable[id] = hopperKindHopper
				props := world.BlockProperties(st)
				var fIdx uint8
				switch props["facing"] {
				case "north":
					fIdx = hopperFacingNorth
				case "south":
					fIdx = hopperFacingSouth
				case "west":
					fIdx = hopperFacingWest
				case "east":
					fIdx = hopperFacingEast
				default:
					fIdx = hopperFacingDown
				}
				var enBit uint8
				enIdx := 0
				if props["enabled"] != "false" {
					enBit = hopperMetaEnabledBit
					enIdx = 1
				}
				hopperBlockMetaTable[id] = fIdx | enBit
				hopperStateByFacingEnabled[fIdx][enIdx] = st

			case "minecraft:chest", "minecraft:trapped_chest":
				hopperContainerKindTable[id] = hopperKindChest
				fam := uint8(0)
				if name == "minecraft:trapped_chest" {
					fam = 1
				}
				hopperBlockMetaTable[id] = encodeChestMeta(st, fam)

			case "minecraft:barrel":
				hopperContainerKindTable[id] = hopperKindBarrel

			case "minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker":
				hopperContainerKindTable[id] = hopperKindFurnace

			case "minecraft:brewing_stand":
				hopperContainerKindTable[id] = hopperKindBrewingStand

			case "minecraft:jukebox":
				hopperContainerKindTable[id] = hopperKindJukebox

			case "minecraft:composter":
				hopperContainerKindTable[id] = hopperKindComposter
				props := world.BlockProperties(st)
				lvl, _ := strconv.Atoi(props["level"])
				if lvl >= 0 && lvl <= 8 {
					hopperBlockMetaTable[id] = uint8(lvl)
					composterStateByLevel[lvl] = st
				}

			case "minecraft:chiseled_bookshelf":
				hopperContainerKindTable[id] = hopperKindChiseledBookshelf

			case "minecraft:crafter":
				hopperContainerKindTable[id] = hopperKindCrafter

			case "minecraft:decorated_pot":
				hopperContainerKindTable[id] = hopperKindDecoratedPot

			case "minecraft:dispenser", "minecraft:dropper":
				hopperContainerKindTable[id] = hopperKindDispenserDropper

			case "minecraft:comparator":
				hopperContainerKindTable[id] = hopperKindComparator

			default:
				if world.IsCopperChestBlock(st) {
					hopperContainerKindTable[id] = hopperKindChest
					hopperBlockMetaTable[id] = encodeChestMeta(st, 2)
				} else if IsShulkerBoxItemOrBlock(name) {
					hopperContainerKindTable[id] = hopperKindShulkerBox
				}
			}
		}
		if id, ok := world.ItemNameToID("minecraft:bucket"); ok {
			hopperBucketItemID = id
		}
		if id, ok := world.ItemNameToID("minecraft:bone_meal"); ok {
			hopperBoneMealItemID = id
		}
	})
}

func encodeChestMeta(st uint16, family uint8) uint8 {
	props := world.BlockProperties(st)
	var typ uint8
	switch props["type"] {
	case "left":
		typ = chestMetaTypeLeft
	case "right":
		typ = chestMetaTypeRight
	default:
		typ = chestMetaTypeSingle
	}
	var face uint8
	switch props["facing"] {
	case "south":
		face = 1
	case "west":
		face = 2
	case "east":
		face = 3
	default:
		face = 0 // north
	}
	return typ | (face << chestMetaFacingShift) | (family << chestMetaFamilyShift)
}

func hopperItemMaxStackSize(stack world.ItemStack) int32 {
	if stack.IsEmpty() {
		return 64
	}
	if id := stack.ItemID; id > 0 && int(id) < len(hopperMaxStackByItemID) {
		if v := hopperMaxStackByItemID[id].Load(); v > 0 {
			return v
		}
		canonName := world.ItemIDToName(id)
		v := DispenserItemMaxStackSize(world.ItemStack{ItemID: id, ID: canonName, Count: 1})
		hopperMaxStackByItemID[id].Store(v)
		if stack.ID == "" || stack.ID == canonName {
			return v
		}
	}
	return DispenserItemMaxStackSize(stack)
}

func hopperStackWithCount(cur world.ItemStack, count int32) world.ItemStack {
	if count <= 0 {
		return world.ItemStack{}
	}
	if cur.ItemID > 0 && cur.ID != "" {
		cur.Count = count
		return cur
	}
	id := cur.ResolvedItemID()
	st := world.NewItemStack(id, count)
	if st.IsEmpty() {
		st = world.NewNamedItemStack(cur.ResolvedID(), count)
	}
	return st
}

func hopperSingleStack(cur world.ItemStack) world.ItemStack {
	return hopperStackWithCount(cur, 1)
}

func isBucketStack(st world.ItemStack) bool {
	initHopperLookupTables()
	if st.ItemID > 0 && hopperBucketItemID > 0 {
		return st.ItemID == hopperBucketItemID
	}
	return canonicalResourceName(st.ResolvedID()) == "minecraft:bucket"
}

// --- Hopper Block State Helpers ---

// IsHopperBlock reports whether state is a `minecraft:hopper` block.
func IsHopperBlock(state uint16) bool {
	initHopperLookupTables()
	return hopperContainerKindTable[state] == hopperKindHopper
}

// HopperFacing returns the output `facing` direction of a `minecraft:hopper`
// block state ("down", "north", "south", "west", or "east"). Note that hoppers
// never face "up"; invalid or missing values default to "down".
func HopperFacing(state uint16) string {
	initHopperLookupTables()
	if hopperContainerKindTable[state] == hopperKindHopper {
		return hopperFacingNames[hopperBlockMetaTable[state]&hopperMetaFacingMask]
	}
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
	initHopperLookupTables()
	if hopperContainerKindTable[state] == hopperKindHopper {
		return (hopperBlockMetaTable[state] & hopperMetaEnabledBit) != 0
	}
	props := world.BlockProperties(state)
	if v, ok := props["enabled"]; ok {
		return v != "false"
	}
	return true
}

// HopperBlockState returns the block state ID for `minecraft:hopper` with the
// given output facing ("down", "north", "south", "west", "east") and enabled flag.
func HopperBlockState(facing string, enabled bool) uint16 {
	initHopperLookupTables()
	var fIdx uint8
	switch facing {
	case "down", "":
		fIdx = hopperFacingDown
	case "north":
		fIdx = hopperFacingNorth
	case "south":
		fIdx = hopperFacingSouth
	case "west":
		fIdx = hopperFacingWest
	case "east":
		fIdx = hopperFacingEast
	default:
		switch strings.ToLower(strings.TrimSpace(facing)) {
		case "north":
			fIdx = hopperFacingNorth
		case "south":
			fIdx = hopperFacingSouth
		case "west":
			fIdx = hopperFacingWest
		case "east":
			fIdx = hopperFacingEast
		default:
			fIdx = hopperFacingDown
		}
	}
	enIdx := 0
	if enabled {
		enIdx = 1
	}
	return hopperStateByFacingEnabled[fIdx][enIdx]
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

func hasAdjacentComparator(cache *world.Cache, x, y, z int) bool {
	initHopperLookupTables()
	if st := cache.GetBlock(x+1, y, z); hopperContainerKindTable[st] == hopperKindComparator {
		return true
	} else if st != world.StateAir && hopperContainerKindTable[cache.GetBlock(x+2, y, z)] == hopperKindComparator {
		return true
	}
	if st := cache.GetBlock(x-1, y, z); hopperContainerKindTable[st] == hopperKindComparator {
		return true
	} else if st != world.StateAir && hopperContainerKindTable[cache.GetBlock(x-2, y, z)] == hopperKindComparator {
		return true
	}
	if st := cache.GetBlock(x, y, z+1); hopperContainerKindTable[st] == hopperKindComparator {
		return true
	} else if st != world.StateAir && hopperContainerKindTable[cache.GetBlock(x, y, z+2)] == hopperKindComparator {
		return true
	}
	if st := cache.GetBlock(x, y, z-1); hopperContainerKindTable[st] == hopperKindComparator {
		return true
	} else if st != world.StateAir && hopperContainerKindTable[cache.GetBlock(x, y, z-2)] == hopperKindComparator {
		return true
	}
	return false
}

func (s *Server) updateHopperComparatorsAndBroadcast(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
}

func (s *Server) updateHopperComparatorsAndBroadcastWithCache(normDim string, cache *world.Cache, x, y, z int, ctx *hopperTickContext) {
	if cache == nil {
		return
	}
	if !hasAdjacentComparator(cache, x, y, z) {
		return
	}
	res := cache.UpdateComparatorsAround(x, y, z)
	if len(res.Changes) > 0 {
		if ctx != nil {
			ctx.entitiesValid = false
		}
		if ctx == nil || ctx.hasPlayers {
			for _, ch := range res.Changes {
				s.broadcastBlockUpdateInDim(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
			}
		}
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
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	if cache == nil {
		return true
	}
	return isHopperBlockEnabledWithCache(cache, x, y, z)
}

func isHopperBlockEnabledWithCache(cache *world.Cache, x, y, z int) bool {
	state := cache.GetBlock(x, y, z)
	initHopperLookupTables()
	if hopperContainerKindTable[state] != hopperKindHopper {
		return false
	}
	if cache.IsBlockPowered(x, y, z) {
		return false
	}
	return (hopperBlockMetaTable[state] & hopperMetaEnabledBit) != 0
}

// UpdateHopperRedstone evaluates redstone power at (dim, x, y, z) and updates
// the `enabled` block state property of a `minecraft:hopper` ("false" when
// powered, "true" when unpowered), matching vanilla HopperBlock.checkPoweredState.
func (s *Server) UpdateHopperRedstone(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	enabled, _ := s.updateHopperRedstoneWithCache(normDim, cache, x, y, z, state, nil)
	return enabled
}

func (s *Server) updateHopperRedstoneWithCache(normDim string, cache *world.Cache, x, y, z int, state uint16, ctx *hopperTickContext) (bool, uint16) {
	initHopperLookupTables()
	if hopperContainerKindTable[state] != hopperKindHopper {
		return false, state
	}
	powered := cache.IsBlockPowered(x, y, z)
	meta := hopperBlockMetaTable[state]
	curEnabled := (meta & hopperMetaEnabledBit) != 0
	wantEnabled := !powered
	if curEnabled == wantEnabled {
		return wantEnabled, state
	}
	enIdx := 0
	if wantEnabled {
		enIdx = 1
	}
	nextSt := hopperStateByFacingEnabled[meta&hopperMetaFacingMask][enIdx]
	if nextSt != 0 {
		_, res := cache.ApplyBlockWithUpdates(x, y, z, nextSt)
		if ctx != nil && len(res.Changes) > 0 {
			ctx.entitiesValid = false
		}
		if ctx == nil || ctx.hasPlayers {
			s.broadcastBlockUpdateInDim(normDim, x, y, z, nextSt)
			for _, ch := range res.Changes {
				s.broadcastBlockUpdateInDim(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
			}
		}
		state = nextSt
	}
	return wantEnabled, state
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
	maxStack := hopperItemMaxStackSize(stack)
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
	maxStack := hopperItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()

	if maxStack > 1 && meta.IsEmpty() && potionType == "" {
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := slots[i]
			if !cur.IsEmpty() && cur.ResolvedItemID() == itemID && cur.Count < maxStack {
				if (metas == nil || metas[i].IsEmpty()) && (potions == nil || potions[i] == "") {
					slots[i] = hopperStackWithCount(cur, cur.Count+1)
					return true
				}
			}
		}
	}
	for i := 0; i < HopperBlockSlotCount; i++ {
		if slots[i].IsEmpty() || slots[i].Count <= 0 {
			slots[i] = hopperSingleStack(stack)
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
	maxStack := hopperItemMaxStackSize(stack)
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
			slots[i] = hopperStackWithCount(cur, cur.Count+take)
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
		slots[i] = hopperStackWithCount(stack, take)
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

// --- Per-Tick Pooled Scratch & Spatial Entity Index ---

type hopperXZKey struct {
	dim string
	x   int
	z   int
}

type hopperIndexedItem struct {
	id      int32
	x, y, z float64
}

type hopperIndexedVehicle struct {
	id      int32
	dim     string
	x, y, z float64
}

type hopperTickContext struct {
	keys               []hopperBlockKey
	ptrs               []*HopperBlockEntity // scratch used only under hs.mu
	readyComposters    []hopperBlockKey
	dirtyStorageChunks []hopperChunkKey
	dirtyFurnaceChunks [][2]int32

	hasPlayers    bool
	noEntities    bool
	entitiesValid bool
	entitiesBuilt bool

	scannedChunks map[uint64]struct{}
	items         []hopperIndexedItem
	itemBuckets   map[hopperXZKey][]int
	itemSlicePool [][]int
	vehicles      []hopperIndexedVehicle
}

var hopperTickCtxPool = sync.Pool{
	New: func() any {
		return &hopperTickContext{
			scannedChunks: make(map[uint64]struct{}, 16),
			itemBuckets:   make(map[hopperXZKey][]int, 32),
		}
	},
}

func acquireHopperTickContext() *hopperTickContext {
	ctx := hopperTickCtxPool.Get().(*hopperTickContext)
	ctx.keys = ctx.keys[:0]
	ctx.readyComposters = ctx.readyComposters[:0]
	ctx.dirtyStorageChunks = ctx.dirtyStorageChunks[:0]
	ctx.dirtyFurnaceChunks = ctx.dirtyFurnaceChunks[:0]
	ctx.hasPlayers = false
	ctx.noEntities = false
	ctx.entitiesValid = false
	ctx.entitiesBuilt = false
	return ctx
}

func releaseHopperTickContext(ctx *hopperTickContext) {
	if ctx == nil {
		return
	}
	clear(ctx.keys)
	ctx.keys = ctx.keys[:0]
	clear(ctx.readyComposters)
	ctx.readyComposters = ctx.readyComposters[:0]
	clear(ctx.dirtyStorageChunks)
	ctx.dirtyStorageChunks = ctx.dirtyStorageChunks[:0]
	ctx.dirtyFurnaceChunks = ctx.dirtyFurnaceChunks[:0]
	if ctx.entitiesBuilt {
		clear(ctx.scannedChunks)
		ctx.items = ctx.items[:0]
		for k, s := range ctx.itemBuckets {
			ctx.itemSlicePool = append(ctx.itemSlicePool, s[:0])
			delete(ctx.itemBuckets, k)
		}
		clear(ctx.vehicles)
		ctx.vehicles = ctx.vehicles[:0]
	}
	hopperTickCtxPool.Put(ctx)
}

func (ctx *hopperTickContext) markDirtyStorageChunk(dim string, cx, cz int32) {
	ck := hopperChunkKey{dim: dim, cx: cx, cz: cz}
	for _, existing := range ctx.dirtyStorageChunks {
		if existing == ck {
			return
		}
	}
	ctx.dirtyStorageChunks = append(ctx.dirtyStorageChunks, ck)
}

func (ctx *hopperTickContext) markDirtyFurnaceChunk(cx, cz int32) {
	ck := [2]int32{cx, cz}
	for _, existing := range ctx.dirtyFurnaceChunks {
		if existing == ck {
			return
		}
	}
	ctx.dirtyFurnaceChunks = append(ctx.dirtyFurnaceChunks, ck)
}

func hopperChunkKey64(cx, cz int32) uint64 {
	return (uint64(uint32(cx)) << 32) | uint64(uint32(cz))
}

func (ctx *hopperTickContext) addItemToBucket(dim string, bx, bz, idx int) {
	key := hopperXZKey{dim: dim, x: bx, z: bz}
	s := ctx.itemBuckets[key]
	if s == nil && len(ctx.itemSlicePool) > 0 {
		n := len(ctx.itemSlicePool) - 1
		s = ctx.itemSlicePool[n][:0]
		ctx.itemSlicePool[n] = nil
		ctx.itemSlicePool = ctx.itemSlicePool[:n]
	}
	ctx.itemBuckets[key] = append(s, idx)
}

func (ctx *hopperTickContext) ensureEntityIndex(s *Server, hs *serverHopperState) {
	if ctx.entitiesBuilt || !ctx.entitiesValid || ctx.noEntities {
		return
	}
	ctx.entitiesBuilt = true
	if s == nil || s.entities == nil {
		ctx.noEntities = true
		return
	}

	// Determine whether fallback minecart inventories exist (almost always false).
	hs.mu.Lock()
	hasFallback := len(hs.minecartFallback) > 0
	hs.mu.Unlock()

	clear(ctx.scannedChunks)
	ctx.items = ctx.items[:0]
	for k, sl := range ctx.itemBuckets {
		ctx.itemSlicePool = append(ctx.itemSlicePool, sl[:0])
		delete(ctx.itemBuckets, k)
	}
	ctx.vehicles = ctx.vehicles[:0]

	// Collect all chunks that could contain items or container vehicles
	// interacting with any ready hopper in ctx.keys (including border neighbors).
	for _, k := range ctx.keys {
		cx, cz := int32(k.x>>4), int32(k.z>>4)
		lx, lz := k.x&15, k.z&15
		minCX, maxCX := cx, cx
		if lx <= 1 {
			minCX = cx - 1
		}
		if lx >= 14 {
			maxCX = cx + 1
		}
		minCZ, maxCZ := cz, cz
		if lz <= 1 {
			minCZ = cz - 1
		}
		if lz >= 14 {
			maxCZ = cz + 1
		}
		for ix := minCX; ix <= maxCX; ix++ {
			for iz := minCZ; iz <= maxCZ; iz++ {
				ctx.scannedChunks[hopperChunkKey64(ix, iz)] = struct{}{}
			}
		}
	}

	// Single scan per unique chunk (zero slice allocations in EntityManager).
	for ck := range ctx.scannedChunks {
		cx := int32(ck >> 32)
		cz := int32(ck)
		s.entities.ForEachInChunkRange(cx, cz, 0, func(ent world.Entity) {
			if ent.IsItem() {
				if ent.IsExperienceOrb() || ent.Item.IsEmpty() {
					return
				}
				idx := len(ctx.items)
				ctx.items = append(ctx.items, hopperIndexedItem{
					id: ent.ID,
					x:  ent.X,
					y:  ent.Y,
					z:  ent.Z,
				})
				dim := ent.EffectiveDimension()
				fx := int(math.Floor(ent.X))
				fz := int(math.Floor(ent.Z))
				onXEdge := ent.X == float64(fx)
				onZEdge := ent.Z == float64(fz)
				ctx.addItemToBucket(dim, fx, fz, idx)
				if onXEdge {
					ctx.addItemToBucket(dim, fx-1, fz, idx)
				}
				if onZEdge {
					ctx.addItemToBucket(dim, fx, fz-1, idx)
				}
				if onXEdge && onZEdge {
					ctx.addItemToBucket(dim, fx-1, fz-1, idx)
				}
				return
			}
			if ent.IsVehicle() || hasFallback {
				ctx.vehicles = append(ctx.vehicles, hopperIndexedVehicle{
					id:  ent.ID,
					dim: ent.EffectiveDimension(),
					x:   ent.X,
					y:   ent.Y,
					z:   ent.Z,
				})
			}
		})
	}
	if len(ctx.vehicles) > 1 {
		slices.SortFunc(ctx.vehicles, func(a, b hopperIndexedVehicle) int {
			return cmp.Compare(a.id, b.id)
		})
	}
}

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
		s.persistChunkFurnaces(ck[0], ck[1])
	}

	return movedCount
}
