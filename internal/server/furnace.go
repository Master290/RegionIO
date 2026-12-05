package server

import (
	"cmp"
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

type furnaceKey struct {
	x, y, z int
}

type furnaceEntry struct {
	key furnaceKey
	f   *world.FurnaceBlockEntity
}

func compareFurnaceEntry(a, b furnaceEntry) int {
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
	loadedChunk    map[[2]int32]bool
	furnaces       map[furnaceKey]*world.FurnaceBlockEntity
	cachedEntries  []furnaceEntry
	entriesGen     uint64
	cachedGen      uint64
	boundOverworld atomic.Pointer[world.Cache]
}

var serverFurnaces sync.Map // map[*Server]*serverFurnaceState

func (s *Server) furnaceState() *serverFurnaceState {
	if v, ok := serverFurnaces.Load(s); ok {
		return v.(*serverFurnaceState)
	}
	actual, _ := serverFurnaces.LoadOrStore(s, &serverFurnaceState{
		loadedChunk: make(map[[2]int32]bool),
		furnaces:    make(map[furnaceKey]*world.FurnaceBlockEntity),
	})
	return actual.(*serverFurnaceState)
}

func (s *Server) furnaceOverworldCache(fs *serverFurnaceState) *world.Cache {
	if s == nil || s.chunks == nil {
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

func (s *Server) ensureFurnacesLoadedLocked(fs *serverFurnaceState) {
	if fs.loadedStore {
		return
	}
	fs.loadedStore = true
	store := s.activeFurnaceStore()
	if store == nil {
		return
	}
	persisted, err := store.LoadAllFurnaces()
	if err != nil {
		return
	}
	for _, f := range persisted {
		key := furnaceKey{f.X, f.Y, f.Z}
		if _, exists := fs.furnaces[key]; !exists {
			cp := f.Clone()
			fs.furnaces[key] = &cp
			fs.entriesGen++
		}
		fs.loadedChunk[[2]int32{int32(f.X >> 4), int32(f.Z >> 4)}] = true
	}
}

func (s *Server) ensureChunkFurnacesLoadedLocked(fs *serverFurnaceState, cx, cz int32) {
	s.ensureFurnacesLoadedLocked(fs)
	ck := [2]int32{cx, cz}
	if fs.loadedChunk[ck] {
		return
	}
	fs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	var persisted []world.FurnaceBlockEntity
	var err error
	if s.chunks != nil {
		persisted, err = s.chunks.LoadChunkFurnaces(cx, cz)
	} else if store := s.activeFurnaceStore(); store != nil {
		persisted, err = store.LoadChunkFurnaces(cx, cz)
	}
	if err != nil {
		return
	}
	for _, f := range persisted {
		key := furnaceKey{f.X, f.Y, f.Z}
		if _, exists := fs.furnaces[key]; !exists {
			cp := f.Clone()
			fs.furnaces[key] = &cp
			fs.entriesGen++
		}
	}
}

func (s *Server) resolveFurnaceIDAt(x, y, z int, fallback string) string {
	if s != nil && s.chunks != nil {
		initFurnaceLookupTables()
		if meta := furnaceBlockMetaTable[s.chunks.GetBlock(x, y, z)]; meta != 0 {
			return furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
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

func (s *Server) getOrCreateFurnaceWithIDLocked(fs *serverFurnaceState, x, y, z int, resolvedID string) *world.FurnaceBlockEntity {
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	key := furnaceKey{x, y, z}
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

func (s *Server) getOrCreateFurnaceLocked(fs *serverFurnaceState, x, y, z int, fallbackID string) *world.FurnaceBlockEntity {
	resolvedID := s.resolveFurnaceIDAt(x, y, z, fallbackID)
	return s.getOrCreateFurnaceWithIDLocked(fs, x, y, z, resolvedID)
}

func (s *Server) collectChunkFurnacesLocked(fs *serverFurnaceState, cx, cz int32) []world.FurnaceBlockEntity {
	var out []world.FurnaceBlockEntity
	for key, f := range fs.furnaces {
		if int32(key.x>>4) == cx && int32(key.z>>4) == cz && f != nil {
			out = append(out, f.Clone())
		}
	}
	return out
}

// FurnaceAt returns a snapshot of the furnace block entity at (x, y, z).
func (s *Server) FurnaceAt(x, y, z int) (world.FurnaceBlockEntity, bool) {
	if s == nil {
		return world.FurnaceBlockEntity{}, false
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil {
		fs.mu.Unlock()
		if s.chunks != nil {
			initFurnaceLookupTables()
			if meta := furnaceBlockMetaTable[s.chunks.GetBlock(x, y, z)]; meta != 0 {
				return world.FurnaceBlockEntity{ID: furnaceBlockEntityIDs[meta&furnaceMetaKindMask], X: x, Y: y, Z: z}, true
			}
		}
		return world.FurnaceBlockEntity{}, false
	}
	cp := f.Clone()
	fs.mu.Unlock()
	return cp, true
}

// SetFurnaceState replaces or inserts the furnace block entity at (f.X, f.Y, f.Z)
// and persists it to the chunk's block_entities list.
func (s *Server) SetFurnaceState(f world.FurnaceBlockEntity) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(f.X>>4), int32(f.Z>>4))
	cp := f.Clone()
	cp.ID = s.resolveFurnaceIDAt(f.X, f.Y, f.Z, f.ID)
	if cp.RecipesUsed == nil {
		cp.RecipesUsed = make(map[string]int32)
	}
	if cp.CookingTotalTime <= 0 && !cp.Items[world.FurnaceSlotInput].IsEmpty() {
		if rec, ok := MatchSmeltingRecipe(cp.ID, cp.Items[world.FurnaceSlotInput]); ok {
			cp.CookingTotalTime = rec.CookingTime
		}
	}
	fs.furnaces[furnaceKey{f.X, f.Y, f.Z}] = &cp
	fs.entriesGen++
	fs.mu.Unlock()
	s.syncFurnaceLitBlockStateAt(f.X, f.Y, f.Z, cp.LitTimeRemaining > 0)
	s.persistChunkFurnaces(int32(f.X>>4), int32(f.Z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, f.X, f.Y, f.Z, nil)
}

// FurnaceSlots returns a copy of the 3 slots (input, fuel, output) in the
// furnace at (x, y, z).
func (s *Server) FurnaceSlots(x, y, z int) [FurnaceSlotCount]world.ItemStack {
	if s == nil {
		return [FurnaceSlotCount]world.ItemStack{}
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil {
		fs.mu.Unlock()
		return [FurnaceSlotCount]world.ItemStack{}
	}
	items := f.Items
	fs.mu.Unlock()
	return items
}

// SetFurnaceSlot updates slot (0=input, 1=fuel, 2=output) in the furnace at
// (x, y, z), resetting cooking progress when the input item changes (matching
// vanilla AbstractFurnaceBlockEntity.setItem).
func (s *Server) SetFurnaceSlot(x, y, z, slot int, stack world.ItemStack) bool {
	if s == nil || slot < 0 || slot >= FurnaceSlotCount {
		return false
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	var normalized world.ItemStack
	if !stack.IsEmpty() {
		normalized = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceLocked(fs, x, y, z, "")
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

	s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	return true
}

func (s *Server) setFurnaceSlotsBatch(x, y, z int, nextSlots [FurnaceSlotCount]world.ItemStack) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	var norm [FurnaceSlotCount]world.ItemStack
	for i := 0; i < FurnaceSlotCount; i++ {
		if !nextSlots[i].IsEmpty() {
			norm[i] = world.NewItemStack(nextSlots[i].ResolvedItemID(), nextSlots[i].Count)
		}
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceLocked(fs, x, y, z, "")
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
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
		s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	}
}

// DropFurnaceContents removes any stored furnace block entity at (x, y, z),
// closes any open furnace screens targeting that position, spawns non-empty
// input/fuel/output stacks as item entities in the world, spawns stored
// smelting XP orbs from RecipesUsed, and updates disk state.
func (s *Server) DropFurnaceContents(x, y, z int) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	key := furnaceKey{x, y, z}
	f := fs.furnaces[key]
	if f != nil {
		delete(fs.furnaces, key)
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
			if cid, key, ok := openFurnaceForSession(sess); ok && key == (furnaceKey{x, y, z}) {
				_ = s.CloseContainer(sess, cid, true)
			}
		}
	}

	if f != nil {
		for _, st := range f.Items {
			if !st.IsEmpty() {
				s.SpawnItemEntity(float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, st)
			}
		}
		if totalXP := calculateFurnaceRecipesXP(f.RecipesUsed); totalXP > 0 {
			s.SpawnExperienceOrbs(float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
		}
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	}
	cache := s.furnaceOverworldCache(fs)
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
}

// AwardFurnaceExperience computes the total stored XP from a furnace's
// RecipesUsed map, clears the map, and spawns experience orbs at the furnace
// (matching AbstractFurnaceBlockEntity.getRecipesToAwardAndPopExperience).
func (s *Server) AwardFurnaceExperience(x, y, z int) int {
	if s == nil {
		return 0
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil || len(f.RecipesUsed) == 0 {
		fs.mu.Unlock()
		return 0
	}
	used := f.RecipesUsed
	f.RecipesUsed = make(map[string]int32)
	fs.mu.Unlock()

	totalXP := calculateFurnaceRecipesXP(used)
	if totalXP > 0 {
		s.SpawnExperienceOrbs(float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
	}
	s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	return totalXP
}
