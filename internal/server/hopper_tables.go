// Hopper static block-state/item-stack lookup tables, block-state helpers,
// comparator/redstone predicates, slot-stack helpers, and per-tick spatial entity index.

package server

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/world"
)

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

// --- Hopper Comparator Signal & Redstone Locking ---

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

// --- Hopper Slot Stack Helpers ---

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
	dirtyFurnaceChunks []furnaceChunkKey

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
	clear(ctx.dirtyFurnaceChunks)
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

func (ctx *hopperTickContext) markDirtyFurnaceChunk(dim string, cx, cz int32) {
	ck := furnaceChunkKey{dim: dim, cx: cx, cz: cz}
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
