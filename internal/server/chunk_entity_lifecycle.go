package server

import (
	"sort"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// BindChunkEntityEvictionHook attaches OnChunkEvicted to cache for dim when
// this server has an attached persistent world store.
func (s *Server) BindChunkEntityEvictionHook(dim string, cache *world.Cache) {
	if s == nil || cache == nil || s.store == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	cache.SetOnChunkEvict(func(cx, cz int32, _ *world.Chunk) {
		s.OnChunkEvicted(normDim, cx, cz)
	})
}

// ensureExistingDimensionEvictionHook attaches the eviction callback to an
// already-initialized non-overworld dimension cache without eagerly triggering
// lazy Nether/End worldgen creation.
func (s *Server) ensureExistingDimensionEvictionHook(dim string) {
	if s == nil || s.store == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	if normDim == world.DimensionOverworld {
		if s.chunks != nil && !s.chunks.HasOnChunkEvict() {
			s.BindChunkEntityEvictionHook(world.DimensionOverworld, s.chunks)
		}
		return
	}
	v, ok := serverDimensions.Load(s)
	if !ok {
		return
	}
	ds, ok := v.(*serverDimensionState)
	if !ok || ds == nil {
		return
	}
	ds.mu.Lock()
	cache := ds.caches[normDim]
	ds.mu.Unlock()
	if cache != nil && !cache.HasOnChunkEvict() {
		s.BindChunkEntityEvictionHook(normDim, cache)
	}
}

// BindAllDimensionChunkEvictionHooks ensures Overworld and any active Nether /
// End caches have their LRU chunk-eviction entity flush hooks attached.
func (s *Server) BindAllDimensionChunkEvictionHooks() {
	if s == nil || s.store == nil {
		return
	}
	if s.chunks != nil {
		s.BindChunkEntityEvictionHook(world.DimensionOverworld, s.chunks)
	}
	if v, ok := serverDimensions.Load(s); ok {
		if ds, ok := v.(*serverDimensionState); ok && ds != nil {
			ds.mu.Lock()
			caches := make(map[string]*world.Cache, len(ds.caches))
			for dim, c := range ds.caches {
				caches[dim] = c
			}
			ds.mu.Unlock()
			for dim, c := range caches {
				if c != nil {
					s.BindChunkEntityEvictionHook(dim, c)
				}
			}
		}
	}
}

// OnChunkEvicted flushes all non-player persistable entities currently inside
// chunk (dim, cx, cz) to that dimension's Vanilla 26.1.2 Anvil entity store
// (`entities/r.<rx>.<rz>.mca`), removes them from live memory (`s.entities` and
// mob tracker state) to keep RAM bounded 24/7, and clears the chunk's hydration
// bit so reloading the chunk re-runs RehydrateEvictedChunkEntities.
func (s *Server) OnChunkEvicted(dim string, cx, cz int32) {
	if s == nil || s.entities == nil || s.closed.Load() {
		return
	}
	normDim := world.NormalizeDimension(dim)

	// Always clear the chunk hydration bit on eviction so reloading this chunk
	// re-runs HydrateLoadedChunk (including RehydrateEvictedChunkEntities).
	s.ClearChunkHydrated(normDim, cx, cz)

	// Collect all non-player entities currently residing in chunk (normDim, cx, cz).
	candidates := s.entities.AppendInChunkRange(nil, cx, cz, 0)
	if len(candidates) == 0 {
		return
	}
	inChunk := make([]world.Entity, 0, len(candidates))
	for i := range candidates {
		e := candidates[i]
		if world.NormalizeDimension(e.EffectiveDimension()) != normDim {
			continue
		}
		if canonicalResourceName(e.TypeName) == "minecraft:player" {
			continue
		}
		inChunk = append(inChunk, e)
	}
	if len(inChunk) == 0 {
		return
	}

	rootStore, closeStore, err := s.openAnvilRootStore(true)
	if err != nil || rootStore == nil {
		return
	}
	defer closeStore()

	dimStore, err := rootStore.AnvilDimensionStore(normDim, true)
	if err != nil || dimStore == nil {
		return
	}

	sort.Slice(inChunk, func(i, j int) bool {
		if inChunk[i].TypeName != inChunk[j].TypeName {
			return inChunk[i].TypeName < inChunk[j].TypeName
		}
		if inChunk[i].X != inChunk[j].X {
			return inChunk[i].X < inChunk[j].X
		}
		if inChunk[i].Y != inChunk[j].Y {
			return inChunk[i].Y < inChunk[j].Y
		}
		if inChunk[i].Z != inChunk[j].Z {
			return inChunk[i].Z < inChunk[j].Z
		}
		return inChunk[i].ID < inChunk[j].ID
	})

	encoded := make([]nbt.Compound, 0, len(inChunk))
	encodedUUIDs := make(map[[16]byte]struct{}, len(inChunk))
	evicted := make([]world.Entity, 0, len(inChunk))
	for i := range inChunk {
		e := &inChunk[i]
		comp, ok := s.encodeVanillaEntityNBT(e)
		if !ok || comp == nil {
			continue
		}
		encoded = append(encoded, *comp)
		if e.UUID != ([16]byte{}) {
			encodedUUIDs[e.UUID] = struct{}{}
		}
		evicted = append(evicted, *e)
	}
	if len(encoded) == 0 {
		return
	}

	// Atomically read-merge-write the chunk's Anvil entity payload, preserving
	// any minecraft:falling_block entities (owned by Store.SaveChunk) and any
	// previously-evicted non-overlapping entities already saved on disk.
	s.entityLifecycleMu.Lock()
	var preserved []nbt.Compound
	if prev, found, loadErr := dimStore.LoadChunkEntitiesNBT(cx, cz); loadErr == nil && found {
		for i := range prev {
			if _, isFB := world.DecodeFallingBlockEntityNBT(&prev[i]); isFB {
				preserved = append(preserved, prev[i])
				continue
			}
			if u, hasUUID := nbtUUIDField(&prev[i], "UUID"); hasUUID {
				if _, replaced := encodedUUIDs[u]; replaced {
					continue
				}
			}
			preserved = append(preserved, prev[i])
		}
	}
	combined := make([]nbt.Compound, 0, len(preserved)+len(encoded))
	combined = append(combined, preserved...)
	combined = append(combined, encoded...)
	saveErr := dimStore.SaveChunkEntitiesNBT(cx, cz, combined)
	s.entityLifecycleMu.Unlock()
	if saveErr != nil {
		// Do not drop live entities from RAM if disk flush failed.
		return
	}

	// Evict successfully flushed entities from live RAM and per-entity trackers.
	for i := range evicted {
		s.evictLiveEntityState(evicted[i])
	}
}

// evictLiveEntityState removes an already-persisted entity from s.entities and
// frees its associated per-entity tracker/subsystem memory.
func (s *Server) evictLiveEntityState(e world.Entity) {
	if s == nil || e.ID <= 0 {
		return
	}
	id := e.ID
	if s.entities != nil {
		s.entities.Remove(id)
	}
	if v, ok := serverTrackers.Load(s); ok {
		if tr, ok := v.(*EntityTracker); ok && tr != nil {
			tr.mu.Lock()
			delete(tr.mobStates, id)
			tr.mu.Unlock()
		}
	}
	if v, ok := mobSystemsManagers.Load(s); ok {
		if mgr, ok := v.(*serverMobSystemsManager); ok && mgr != nil {
			mgr.mu.Lock()
			delete(mgr.meta, id)
			mgr.mu.Unlock()
		}
	}
	if v, ok := serverTamedManagers.Load(s); ok {
		if mgr, ok := v.(*tamedMobManager); ok && mgr != nil {
			mgr.mu.Lock()
			delete(mgr.mobs, id)
			mgr.mu.Unlock()
		}
	}
	if v, ok := serverDecorationTrackers.Load(s); ok {
		if dt, ok := v.(*decorationTracker); ok && dt != nil {
			dt.mu.Lock()
			delete(dt.itemFrames, id)
			delete(dt.paintings, id)
			delete(dt.armorStands, id)
			dt.mu.Unlock()
		}
	}
	if v, ok := serverVehicleManagers.Load(s); ok {
		if vm, ok := v.(*serverVehicleManager); ok && vm != nil {
			vm.mu.Lock()
			delete(vm.vehicles, id)
			vm.vehicleCount.Store(int32(len(vm.vehicles)))
			vm.mu.Unlock()
		}
	}
	if v, ok := serverVillagers.Load(s); ok {
		if vt, ok := v.(*serverVillagerTracker); ok && vt != nil {
			vt.mu.Lock()
			delete(vt.villagers, id)
			vt.mu.Unlock()
		}
	}
}

// RehydrateEvictedChunkEntities loads persisted entities for chunk (dim, cx, cz)
// from that dimension's Anvil `entities/r.<rx>.<rz>.mca` store and respawns any
// entity whose UUID is not already live in `s.entities` (preventing duplicate
// spawns on startup when LoadWorldEntitiesFromAnvil already loaded them).
// Returns the number of entities respawned.
func (s *Server) RehydrateEvictedChunkEntities(dim string, cx, cz int32) int {
	if s == nil || s.entities == nil || s.closed.Load() {
		return 0
	}
	normDim := world.NormalizeDimension(dim)

	s.entityLifecycleMu.Lock()
	defer s.entityLifecycleMu.Unlock()

	rootStore, closeStore, err := s.openAnvilRootStore(false)
	if err != nil || rootStore == nil {
		return 0
	}
	defer closeStore()

	var stores []*world.Store
	if primary, err := rootStore.AnvilDimensionStore(normDim, false); err == nil && primary != nil {
		stores = append(stores, primary)
	}
	if alt, err := rootStore.AlternateDimensionAnvilStore(normDim); err == nil && alt != nil {
		stores = append(stores, alt)
	}
	if len(stores) == 0 {
		return 0
	}

	var loaded []nbt.Compound
	for _, ds := range stores {
		ents, found, loadErr := ds.LoadChunkEntitiesNBT(cx, cz)
		if loadErr != nil || !found || len(ents) == 0 {
			continue
		}
		loaded = append(loaded, ents...)
	}
	if len(loaded) == 0 {
		return 0
	}

	existingUUIDs, existingSpec := s.snapshotExistingEntitiesForDedup()
	respawned := 0
	for i := range loaded {
		if _, isFB := world.DecodeFallingBlockEntityNBT(&loaded[i]); isFB {
			continue
		}
		if s.spawnVanillaEntityFromNBT(normDim, &loaded[i], existingUUIDs, &existingSpec) {
			respawned++
		}
	}
	return respawned
}
