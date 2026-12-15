package server

import (
	"cmp"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"regionio/internal/world"
)

// --- Precomputed Furnace Block State Lookup Tables (Zero-Alloc Hot Path) ---

const (
	furnaceMetaNone        uint8 = 0
	furnaceMetaKindFurnace uint8 = 1
	furnaceMetaKindBlast   uint8 = 2
	furnaceMetaKindSmoker  uint8 = 3
	furnaceMetaKindMask    uint8 = 0x03
	furnaceMetaFacingShift uint8 = 2
	furnaceMetaFacingMask  uint8 = 0x03
	furnaceMetaLitBit      uint8 = 0x10
)

var (
	furnaceBlockEntityIDs = [4]string{
		"",
		"minecraft:furnace",
		"minecraft:blast_furnace",
		"minecraft:smoker",
	}
	furnaceMenuTypes = [4]int32{
		0,
		MenuTypeFurnace,
		MenuTypeBlastFurnace,
		MenuTypeSmoker,
	}
	furnaceMenuTitles = [4]string{
		"",
		"Furnace",
		"Blast Furnace",
		"Smoker",
	}

	furnaceLookupOnce           sync.Once
	furnaceBlockMetaTable       [65536]uint8
	furnaceStateByKindFacingLit [4][4][2]uint16
)

func initFurnaceLookupTables() {
	furnaceLookupOnce.Do(func() {
		facings := [4]string{"north", "south", "west", "east"}
		lits := [2]string{"false", "true"}
		props := map[string]string{"facing": "", "lit": ""}
		for kind := uint8(1); kind <= 3; kind++ {
			name := furnaceBlockEntityIDs[kind]
			for fIdx, facing := range facings {
				props["facing"] = facing
				for litIdx, litStr := range lits {
					props["lit"] = litStr
					st, ok := world.BlockStateIDByProperties(name, props)
					if !ok {
						continue
					}
					meta := kind | (uint8(fIdx) << furnaceMetaFacingShift)
					if litIdx == 1 {
						meta |= furnaceMetaLitBit
					}
					furnaceBlockMetaTable[st] = meta
					furnaceStateByKindFacingLit[kind][fIdx][litIdx] = st
				}
			}
		}
	})
}

func furnaceStateSetLitFast(state uint16, lit bool) (uint16, bool) {
	initFurnaceLookupTables()
	meta := furnaceBlockMetaTable[state]
	if meta == 0 {
		return state, false
	}
	kind := meta & furnaceMetaKindMask
	facing := (meta >> furnaceMetaFacingShift) & furnaceMetaFacingMask
	litIdx := 0
	if lit {
		litIdx = 1
	}
	next := furnaceStateByKindFacingLit[kind][facing][litIdx]
	if next == 0 {
		return world.SetFurnaceStateLit(state, lit)
	}
	return next, true
}

// IsFurnaceBlock reports whether state is a furnace, blast_furnace, or smoker.
func IsFurnaceBlock(state uint16) bool {
	initFurnaceLookupTables()
	return furnaceBlockMetaTable[state] != 0
}

// FurnaceMenuInfo returns the MenuType ID, canonical block entity ID, and
// default window title for a furnace, blast_furnace, or smoker block state.
func FurnaceMenuInfo(state uint16) (menuType int32, blockEntityID, title string, ok bool) {
	initFurnaceLookupTables()
	meta := furnaceBlockMetaTable[state]
	if meta == 0 {
		return 0, "", "", false
	}
	kind := meta & furnaceMetaKindMask
	return furnaceMenuTypes[kind], furnaceBlockEntityIDs[kind], furnaceMenuTitles[kind], true
}

func furnaceMenuAndTitleForID(blockEntityID string) (int32, string) {
	switch blockEntityID {
	case "minecraft:furnace":
		return MenuTypeFurnace, "Furnace"
	case "minecraft:blast_furnace":
		return MenuTypeBlastFurnace, "Blast Furnace"
	case "minecraft:smoker":
		return MenuTypeSmoker, "Smoker"
	}
	switch canonicalResourceName(blockEntityID) {
	case "minecraft:blast_furnace":
		return MenuTypeBlastFurnace, "Blast Furnace"
	case "minecraft:smoker":
		return MenuTypeSmoker, "Smoker"
	default:
		return MenuTypeFurnace, "Furnace"
	}
}

func furnaceIDForMenuType(menuType int32) string {
	switch menuType {
	case MenuTypeBlastFurnace:
		return "minecraft:blast_furnace"
	case MenuTypeSmoker:
		return "minecraft:smoker"
	default:
		return "minecraft:furnace"
	}
}

func normalizeFurnaceDim(dim string) string {
	switch dim {
	case "", world.DimensionOverworld:
		return world.DimensionOverworld
	case world.DimensionNether:
		return world.DimensionNether
	case world.DimensionEnd:
		return world.DimensionEnd
	default:
		return world.NormalizeDimension(dim)
	}
}

type furnaceKey struct {
	dim     string
	x, y, z int
}

type furnaceChunkKey struct {
	dim    string
	cx, cz int32
}

type furnaceEntry struct {
	key furnaceKey
	f   *world.FurnaceBlockEntity
}

func compareFurnaceEntry(a, b furnaceEntry) int {
	if c := cmp.Compare(a.key.dim, b.key.dim); c != 0 {
		return c
	}
	if c := cmp.Compare(a.key.y, b.key.y); c != 0 {
		return c
	}
	if c := cmp.Compare(a.key.z, b.key.z); c != 0 {
		return c
	}
	return cmp.Compare(a.key.x, b.key.x)
}

type serverFurnaceState struct {
	mu             sync.Mutex
	loadedStore    bool
	loadedChunk    map[furnaceChunkKey]bool
	furnaces       map[furnaceKey]*world.FurnaceBlockEntity
	cachedEntries  []furnaceEntry
	entriesGen     uint64
	cachedGen      uint64
	boundOverworld atomic.Pointer[world.Cache]
	boundNether    atomic.Pointer[world.Cache]
	boundEnd       atomic.Pointer[world.Cache]
}

func (s *Server) furnaceState() *serverFurnaceState {
	if s == nil {
		return &serverFurnaceState{
			loadedChunk: make(map[furnaceChunkKey]bool),
			furnaces:    make(map[furnaceKey]*world.FurnaceBlockEntity),
		}
	}
	return loadOrInitCore(&s.blockEntities.furnaces, func() *serverFurnaceState {
		return &serverFurnaceState{
			loadedChunk: make(map[furnaceChunkKey]bool),
			furnaces:    make(map[furnaceKey]*world.FurnaceBlockEntity),
		}
	})
}

func (s *Server) furnaceDimCache(fs *serverFurnaceState, dim string) *world.Cache {
	if s == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	switch normDim {
	case world.DimensionOverworld:
		if s.chunks == nil {
			return nil
		}
		if fs.boundOverworld.Load() == s.chunks {
			return s.chunks
		}
		cache := s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
		if cache != nil && cache == s.chunks {
			fs.boundOverworld.Store(cache)
		}
		return cache
	case world.DimensionNether:
		if c := fs.boundNether.Load(); c != nil {
			return c
		}
		cache := s.BindNoteBlockAndJukeboxRedstone(world.DimensionNether)
		if cache != nil {
			fs.boundNether.Store(cache)
		}
		return cache
	case world.DimensionEnd:
		if c := fs.boundEnd.Load(); c != nil {
			return c
		}
		cache := s.BindNoteBlockAndJukeboxRedstone(world.DimensionEnd)
		if cache != nil {
			fs.boundEnd.Store(cache)
		}
		return cache
	default:
		return s.BindNoteBlockAndJukeboxRedstone(normDim)
	}
}

func (s *Server) furnaceDimCacheFast(fs *serverFurnaceState, normDim string) *world.Cache {
	if s == nil {
		return nil
	}
	switch normDim {
	case world.DimensionOverworld:
		if c := fs.boundOverworld.Load(); c != nil && c == s.chunks {
			return c
		}
		return s.chunks
	case world.DimensionNether:
		if c := fs.boundNether.Load(); c != nil {
			return c
		}
		return s.loadedDimensionCache(world.DimensionNether)
	case world.DimensionEnd:
		if c := fs.boundEnd.Load(); c != nil {
			return c
		}
		return s.loadedDimensionCache(world.DimensionEnd)
	default:
		return s.loadedDimensionCache(normDim)
	}
}

func (s *Server) furnaceOverworldCache(fs *serverFurnaceState) *world.Cache {
	return s.furnaceDimCache(fs, world.DimensionOverworld)
}

func (fs *serverFurnaceState) rebuildCachedEntriesLocked() {
	n := len(fs.furnaces)
	if cap(fs.cachedEntries) < n {
		fs.cachedEntries = make([]furnaceEntry, 0, n)
	} else {
		clear(fs.cachedEntries)
		fs.cachedEntries = fs.cachedEntries[:0]
	}
	for k, f := range fs.furnaces {
		fs.cachedEntries = append(fs.cachedEntries, furnaceEntry{key: k, f: f})
	}
	if len(fs.cachedEntries) > 1 {
		slices.SortFunc(fs.cachedEntries, compareFurnaceEntry)
	}
	fs.cachedGen = fs.entriesGen
}

func (s *Server) activeFurnaceStore() *world.Store {
	if s == nil {
		return nil
	}
	if s.store != nil {
		return s.store
	}
	if s.chunks != nil {
		return s.chunks.Store()
	}
	return nil
}

func (s *Server) activeFurnaceStoreForDim(normDim string) *world.Store {
	if s == nil {
		return nil
	}
	if normDim == world.DimensionOverworld {
		return s.activeFurnaceStore()
	}
	if cache := s.loadedDimensionCache(normDim); cache != nil && cache.Store() != nil {
		return cache.Store()
	}
	if s.store != nil && s.cfg.WorldDir != "" {
		if _, err := os.Stat(world.DimensionStorageDir(s.cfg.WorldDir, normDim)); err == nil {
			if ds, err := s.store.DimensionStore(normDim); err == nil {
				return ds
			}
		}
	}
	return nil
}

func (s *Server) ensureFurnacesLoadedLocked(fs *serverFurnaceState) {
	if fs.loadedStore {
		return
	}
	fs.loadedStore = true
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		store := s.activeFurnaceStoreForDim(dim)
		if store == nil {
			continue
		}
		persisted, err := store.LoadAllFurnaces()
		if err != nil {
			continue
		}
		for _, f := range persisted {
			key := furnaceKey{dim: dim, x: f.X, y: f.Y, z: f.Z}
			if _, exists := fs.furnaces[key]; !exists {
				cp := f.Clone()
				fs.furnaces[key] = &cp
				fs.entriesGen++
			}
			fs.loadedChunk[furnaceChunkKey{dim: dim, cx: int32(f.X >> 4), cz: int32(f.Z >> 4)}] = true
		}
	}
}

func (s *Server) ensureChunkFurnacesLoadedLockedInDim(fs *serverFurnaceState, dim string, cx, cz int32) {
	s.ensureFurnacesLoadedLocked(fs)
	normDim := normalizeFurnaceDim(dim)
	ck := furnaceChunkKey{dim: normDim, cx: cx, cz: cz}
	if fs.loadedChunk[ck] {
		return
	}
	fs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	var persisted []world.FurnaceBlockEntity
	var err error
	if cache := s.furnaceDimCacheFast(fs, normDim); cache != nil {
		persisted, err = cache.LoadChunkFurnaces(cx, cz)
	} else if store := s.activeFurnaceStoreForDim(normDim); store != nil {
		persisted, err = store.LoadChunkFurnaces(cx, cz)
	}
	if err != nil {
		return
	}
	for _, f := range persisted {
		key := furnaceKey{dim: normDim, x: f.X, y: f.Y, z: f.Z}
		if _, exists := fs.furnaces[key]; !exists {
			cp := f.Clone()
			fs.furnaces[key] = &cp
			fs.entriesGen++
		}
	}
}

func (s *Server) ensureChunkFurnacesLoadedLocked(fs *serverFurnaceState, cx, cz int32) {
	s.ensureChunkFurnacesLoadedLockedInDim(fs, world.DimensionOverworld, cx, cz)
}

func (s *Server) resolveFurnaceIDInDim(dim string, x, y, z int, fallback string) string {
	normDim := normalizeFurnaceDim(dim)
	if s != nil {
		if cache := s.DimensionChunks(normDim); cache != nil {
			initFurnaceLookupTables()
			if meta := furnaceBlockMetaTable[cache.GetBlock(x, y, z)]; meta != 0 {
				return furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
			}
		}
	}
	switch fallback {
	case "minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker":
		return fallback
	}
	if world.IsFurnaceBlockID(fallback) {
		return canonicalResourceName(fallback)
	}
	return "minecraft:furnace"
}

func (s *Server) resolveFurnaceIDAt(x, y, z int, fallback string) string {
	return s.resolveFurnaceIDInDim(world.DimensionOverworld, x, y, z, fallback)
}

func (s *Server) getOrCreateFurnaceWithIDLockedInDim(fs *serverFurnaceState, dim string, x, y, z int, resolvedID string) *world.FurnaceBlockEntity {
	normDim := normalizeFurnaceDim(dim)
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
	key := furnaceKey{dim: normDim, x: x, y: y, z: z}
	f := fs.furnaces[key]
	if f == nil {
		f = &world.FurnaceBlockEntity{
			ID:          resolvedID,
			X:           x,
			Y:           y,
			Z:           z,
			RecipesUsed: make(map[string]int32),
		}
		fs.furnaces[key] = f
		fs.entriesGen++
	} else if resolvedID != "" {
		f.ID = resolvedID
	}
	return f
}

func (s *Server) getOrCreateFurnaceWithIDLocked(fs *serverFurnaceState, x, y, z int, resolvedID string) *world.FurnaceBlockEntity {
	return s.getOrCreateFurnaceWithIDLockedInDim(fs, world.DimensionOverworld, x, y, z, resolvedID)
}

func (s *Server) getOrCreateFurnaceLockedInDim(fs *serverFurnaceState, dim string, x, y, z int, fallbackID string) *world.FurnaceBlockEntity {
	resolvedID := s.resolveFurnaceIDInDim(dim, x, y, z, fallbackID)
	return s.getOrCreateFurnaceWithIDLockedInDim(fs, dim, x, y, z, resolvedID)
}

func (s *Server) getOrCreateFurnaceLocked(fs *serverFurnaceState, x, y, z int, fallbackID string) *world.FurnaceBlockEntity {
	return s.getOrCreateFurnaceLockedInDim(fs, world.DimensionOverworld, x, y, z, fallbackID)
}

func (s *Server) collectChunkFurnacesLockedInDim(fs *serverFurnaceState, dim string, cx, cz int32) []world.FurnaceBlockEntity {
	normDim := normalizeFurnaceDim(dim)
	var out []world.FurnaceBlockEntity
	for key, f := range fs.furnaces {
		if key.dim == normDim && int32(key.x>>4) == cx && int32(key.z>>4) == cz && f != nil {
			out = append(out, f.Clone())
		}
	}
	return out
}

func (s *Server) collectChunkFurnacesLocked(fs *serverFurnaceState, cx, cz int32) []world.FurnaceBlockEntity {
	return s.collectChunkFurnacesLockedInDim(fs, world.DimensionOverworld, cx, cz)
}

// FurnaceAt returns a snapshot of the Overworld furnace block entity at (x, y, z).
func (s *Server) FurnaceAt(x, y, z int) (world.FurnaceBlockEntity, bool) {
	return s.FurnaceAtInDim(world.DimensionOverworld, x, y, z)
}

// FurnaceAtInDim returns a snapshot of the furnace block entity at (x, y, z) in dim.
func (s *Server) FurnaceAtInDim(dim string, x, y, z int) (world.FurnaceBlockEntity, bool) {
	if s == nil {
		return world.FurnaceBlockEntity{}, false
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{dim: normDim, x: x, y: y, z: z}]
	if f == nil {
		fs.mu.Unlock()
		if cache := s.DimensionChunks(normDim); cache != nil {
			initFurnaceLookupTables()
			if meta := furnaceBlockMetaTable[cache.GetBlock(x, y, z)]; meta != 0 {
				return world.FurnaceBlockEntity{ID: furnaceBlockEntityIDs[meta&furnaceMetaKindMask], X: x, Y: y, Z: z}, true
			}
		}
		return world.FurnaceBlockEntity{}, false
	}
	cp := f.Clone()
	fs.mu.Unlock()
	return cp, true
}

// SetFurnaceState replaces or inserts the Overworld furnace block entity at
// (f.X, f.Y, f.Z) and persists it to the chunk's block_entities list.
func (s *Server) SetFurnaceState(f world.FurnaceBlockEntity) {
	s.SetFurnaceStateInDim(world.DimensionOverworld, f)
}

// SetFurnaceStateInDim replaces or inserts the furnace block entity at
// (f.X, f.Y, f.Z) in dim and persists it to the chunk's block_entities list.
func (s *Server) SetFurnaceStateInDim(dim string, f world.FurnaceBlockEntity) {
	if s == nil {
		return
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	cache := s.furnaceDimCache(fs, normDim)
	resolvedID := s.resolveFurnaceIDInDim(normDim, f.X, f.Y, f.Z, f.ID)
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(f.X>>4), int32(f.Z>>4))
	cp := f.Clone()
	cp.ID = resolvedID
	if cp.RecipesUsed == nil {
		cp.RecipesUsed = make(map[string]int32)
	}
	if cp.CookingTotalTime <= 0 && !cp.Items[world.FurnaceSlotInput].IsEmpty() {
		if rec, ok := MatchSmeltingRecipe(cp.ID, cp.Items[world.FurnaceSlotInput]); ok {
			cp.CookingTotalTime = rec.CookingTime
		}
	}
	fs.furnaces[furnaceKey{dim: normDim, x: f.X, y: f.Y, z: f.Z}] = &cp
	fs.entriesGen++
	fs.mu.Unlock()
	s.syncFurnaceLitBlockStateInDim(normDim, f.X, f.Y, f.Z, cp.LitTimeRemaining > 0)
	s.persistChunkFurnacesInDim(normDim, int32(f.X>>4), int32(f.Z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, f.X, f.Y, f.Z, nil)
}

// FurnaceSlots returns a copy of the 3 slots (input, fuel, output) in the
// Overworld furnace at (x, y, z).
func (s *Server) FurnaceSlots(x, y, z int) [FurnaceSlotCount]world.ItemStack {
	return s.FurnaceSlotsInDim(world.DimensionOverworld, x, y, z)
}

// FurnaceSlotsInDim returns a copy of the 3 slots (input, fuel, output) in the
// furnace at (x, y, z) in dim.
func (s *Server) FurnaceSlotsInDim(dim string, x, y, z int) [FurnaceSlotCount]world.ItemStack {
	if s == nil {
		return [FurnaceSlotCount]world.ItemStack{}
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{dim: normDim, x: x, y: y, z: z}]
	if f == nil {
		fs.mu.Unlock()
		return [FurnaceSlotCount]world.ItemStack{}
	}
	items := f.Items
	fs.mu.Unlock()
	return items
}

// SetFurnaceSlot updates slot (0=input, 1=fuel, 2=output) in the Overworld
// furnace at (x, y, z), resetting cooking progress when the input item changes
// (matching vanilla AbstractFurnaceBlockEntity.setItem).
func (s *Server) SetFurnaceSlot(x, y, z, slot int, stack world.ItemStack) bool {
	return s.SetFurnaceSlotInDim(world.DimensionOverworld, x, y, z, slot, stack)
}

// SetFurnaceSlotInDim updates slot (0=input, 1=fuel, 2=output) in the furnace
// at (x, y, z) in dim, resetting cooking progress when the input item changes.
func (s *Server) SetFurnaceSlotInDim(dim string, x, y, z, slot int, stack world.ItemStack) bool {
	if s == nil || slot < 0 || slot >= FurnaceSlotCount {
		return false
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	cache := s.furnaceDimCache(fs, normDim)
	resolvedID := s.resolveFurnaceIDInDim(normDim, x, y, z, "")
	var normalized world.ItemStack
	if !stack.IsEmpty() {
		normalized = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLockedInDim(fs, normDim, x, y, z, resolvedID)
	prev := f.Items[slot]
	f.Items[slot] = normalized
	if slot == world.FurnaceSlotInput {
		sameItem := !prev.IsEmpty() && !normalized.IsEmpty() && prev.ResolvedItemID() == normalized.ResolvedItemID()
		if !sameItem {
			f.CookingTimer = 0
			if rec, ok := MatchSmeltingRecipe(f.ID, normalized); ok {
				f.CookingTotalTime = rec.CookingTime
			} else {
				f.CookingTotalTime = 0
			}
		}
	}
	fs.mu.Unlock()

	s.persistChunkFurnacesInDim(normDim, int32(x>>4), int32(z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
	return true
}

func (s *Server) setFurnaceSlotsBatch(x, y, z int, nextSlots [FurnaceSlotCount]world.ItemStack) {
	s.setFurnaceSlotsBatchInDim(world.DimensionOverworld, x, y, z, nextSlots)
}

func (s *Server) setFurnaceSlotsBatchInDim(dim string, x, y, z int, nextSlots [FurnaceSlotCount]world.ItemStack) {
	if s == nil {
		return
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	cache := s.furnaceDimCache(fs, normDim)
	resolvedID := s.resolveFurnaceIDInDim(normDim, x, y, z, "")
	var norm [FurnaceSlotCount]world.ItemStack
	for i := 0; i < FurnaceSlotCount; i++ {
		if !nextSlots[i].IsEmpty() {
			norm[i] = world.NewItemStack(nextSlots[i].ResolvedItemID(), nextSlots[i].Count)
		}
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLockedInDim(fs, normDim, x, y, z, resolvedID)
	anyChanged := false
	for slot := 0; slot < FurnaceSlotCount; slot++ {
		prev := f.Items[slot]
		if prev == norm[slot] {
			continue
		}
		anyChanged = true
		f.Items[slot] = norm[slot]
		if slot == world.FurnaceSlotInput {
			sameItem := !prev.IsEmpty() && !norm[slot].IsEmpty() && prev.ResolvedItemID() == norm[slot].ResolvedItemID()
			if !sameItem {
				f.CookingTimer = 0
				if rec, ok := MatchSmeltingRecipe(f.ID, norm[slot]); ok {
					f.CookingTotalTime = rec.CookingTime
				} else {
					f.CookingTotalTime = 0
				}
			}
		}
	}
	fs.mu.Unlock()

	if anyChanged {
		s.persistChunkFurnacesInDim(normDim, int32(x>>4), int32(z>>4))
		s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
	}
}

// DropFurnaceContents removes any stored Overworld furnace block entity at
// (x, y, z), closes any open furnace screens targeting that position, spawns
// non-empty input/fuel/output stacks as item entities, spawns stored smelting
// XP orbs, and updates disk state.
func (s *Server) DropFurnaceContents(x, y, z int) {
	s.DropFurnaceContentsInDim(world.DimensionOverworld, x, y, z)
}

// DropFurnaceContentsInDim removes any stored furnace block entity at (x, y, z)
// in dim, closes any open furnace screens targeting that position, spawns
// non-empty input/fuel/output stacks and stored smelting XP orbs in dim, and
// updates disk state.
func (s *Server) DropFurnaceContentsInDim(dim string, x, y, z int) {
	if s == nil {
		return
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	targetKey := furnaceKey{dim: normDim, x: x, y: y, z: z}
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
	f := fs.furnaces[targetKey]
	if f != nil {
		delete(fs.furnaces, targetKey)
		fs.entriesGen++
	}
	fs.mu.Unlock()

	// Close any viewer screens open on this furnace.
	if s.hasConnectedPlayers() {
		s.playersMu.RLock()
		sessions := make([]*PlayerSession, 0, len(s.players))
		for _, sess := range s.players {
			sessions = append(sessions, sess)
		}
		s.playersMu.RUnlock()
		for _, sess := range sessions {
			if cid, key, ok := openFurnaceForSession(sess); ok && key == targetKey {
				_ = s.CloseContainer(sess, cid, true)
			}
		}
	}

	if f != nil {
		for _, st := range f.Items {
			if !st.IsEmpty() {
				_, _ = s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, st)
			}
		}
		if totalXP := calculateFurnaceRecipesXP(f.RecipesUsed); totalXP > 0 {
			s.SpawnExperienceOrbsInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
		}
		s.persistChunkFurnacesInDim(normDim, int32(x>>4), int32(z>>4))
	}
	cache := s.furnaceDimCache(fs, normDim)
	s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
}

// AwardFurnaceExperience computes the total stored XP from an Overworld
// furnace's RecipesUsed map, clears the map, and spawns experience orbs at the
// furnace (matching AbstractFurnaceBlockEntity.getRecipesToAwardAndPopExperience).
func (s *Server) AwardFurnaceExperience(x, y, z int) int {
	return s.AwardFurnaceExperienceInDim(world.DimensionOverworld, x, y, z)
}

// AwardFurnaceExperienceInDim computes the total stored XP from the furnace at
// (x, y, z) in dim, clears its RecipesUsed map, and spawns experience orbs in dim.
func (s *Server) AwardFurnaceExperienceInDim(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{dim: normDim, x: x, y: y, z: z}]
	if f == nil || len(f.RecipesUsed) == 0 {
		fs.mu.Unlock()
		return 0
	}
	used := f.RecipesUsed
	f.RecipesUsed = make(map[string]int32)
	fs.mu.Unlock()

	totalXP := calculateFurnaceRecipesXP(used)
	if totalXP > 0 {
		s.SpawnExperienceOrbsInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
	}
	s.persistChunkFurnacesInDim(normDim, int32(x>>4), int32(z>>4))
	return totalXP
}
