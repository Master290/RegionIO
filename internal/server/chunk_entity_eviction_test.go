package server

import (
	"os"
	"path/filepath"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

func TestChunkEntityEvictionAndReloadRehydration(t *testing.T) {
	worldDir := t.TempDir()
	store, err := world.NewStoreForSeed(worldDir, 12345)
	if err != nil {
		t.Fatalf("NewStoreForSeed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const maxChunks = 4
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.MaxCachedChunks = maxChunks
	cfg.CompressionThreshold = -1

	cache := world.NewCacheWithLimit(-1, world.GenerateFlat, store, maxChunks)
	srv, err := NewWithCacheAndStore(cfg, cache, store)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	// 1. Load & hydrate chunk (0, 0).
	_ = cache.GetBlock(4, world.FlatSurfaceY, 4)
	if !cache.IsChunkLoaded(0, 0) {
		t.Fatal("expected chunk (0,0) to be loaded")
	}
	if !srv.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, nil) {
		t.Fatal("expected initial HydrateLoadedChunk(0,0) to return true")
	}

	// Pre-seed a minecraft:falling_block entity in chunk (0,0)'s Anvil entity
	// region to verify OnChunkEvicted preserves existing falling_block entries.
	fallingComp := world.EncodeFallingBlockEntityNBT(world.FallingBlockEntitySnapshot{
		X:          3.5,
		Y:          65.0,
		Z:          3.5,
		BlockState: world.StateSand,
		Time:       5,
		DropItem:   true,
	})
	if err := store.SaveChunkEntitiesNBT(0, 0, []nbt.Compound{*fallingComp}); err != nil {
		t.Fatalf("seed falling_block: %v", err)
	}

	// 2. Spawn rich mobs inside chunk (0, 0): tamed wolf, dyed sheared sheep, and pig.
	wolfID, err := srv.SpawnMobInDimension(world.DimensionOverworld, 5.5, float64(world.FlatSurfaceY+1), 6.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("spawn wolf: %v", err)
	}
	ownerUUID := [16]byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x47, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01}
	srv.SetMobCustomName2612(wolfID, "Buddy")
	srv.SetMobCustomNameVisible2612(wolfID, true)
	srv.SetMobPersistenceRequired2612(wolfID, true)
	srv.SetWolfVariant(wolfID, "minecraft:ashen")
	tmgr := srv.tamedManager()
	wst := srv.ensureTamedMobState(wolfID, MobTypeWolf)
	tmgr.mu.Lock()
	wst.Tamed = true
	wst.Sitting = true
	wst.OwnerUUID = ownerUUID
	wst.CollarColor = 11 // blue
	tmgr.mu.Unlock()
	srv.SetMobHealth(wolfID, 17.5)
	srv.Entities().Update(wolfID, func(e *world.Entity) {
		e.MaxHealth = 40.0
		e.Health = 17.5
	})

	sheepID, err := srv.SpawnMobInDimension(world.DimensionOverworld, 9.25, float64(world.FlatSurfaceY+1), 10.75, MobTypeSheep)
	if err != nil {
		t.Fatalf("spawn sheep: %v", err)
	}
	srv.SetMobCustomName2612(sheepID, "Woolly")
	srv.SetSheepColor(sheepID, 10)
	srv.SetSheepSheared(sheepID, true)
	srv.SetMobHealth(sheepID, 6.0)
	srv.Entities().Update(sheepID, func(e *world.Entity) {
		e.Health = 6.0
	})

	pigID, err := srv.SpawnMobInDimension(world.DimensionOverworld, 12.0, float64(world.FlatSurfaceY+1), 2.5, MobTypePig)
	if err != nil {
		t.Fatalf("spawn pig: %v", err)
	}

	wolfEnt := srv.Entities().Get(wolfID)
	sheepEnt := srv.Entities().Get(sheepID)
	pigEnt := srv.Entities().Get(pigID)
	if wolfEnt == nil || sheepEnt == nil || pigEnt == nil {
		t.Fatal("expected spawned mobs to exist in live EntityManager")
	}
	wolfUUID := wolfEnt.UUID
	sheepUUID := sheepEnt.UUID
	pigUUID := pigEnt.UUID

	// Verify tracker already holds mob state entries (from SetMobHealth / SetSheepSheared)
	// so we can assert eviction cleans up tracker memory too.
	tr := srv.entityTracker()
	tr.mu.Lock()
	_, wolfTrackedBefore := tr.mobStates[wolfID]
	_, sheepTrackedBefore := tr.mobStates[sheepID]
	tr.mu.Unlock()
	if !wolfTrackedBefore || !sheepTrackedBefore {
		t.Fatalf("expected tracker mobStates before eviction (wolf=%v, sheep=%v)", wolfTrackedBefore, sheepTrackedBefore)
	}

	if got := srv.Entities().Count(); got != 3 {
		t.Fatalf("live entities before eviction = %d, want 3", got)
	}

	// 3. Force LRU eviction of chunk (0, 0) by loading maxChunks + 4 other chunks.
	for cx := int32(1); cx <= maxChunks+4; cx++ {
		_ = cache.GetBlock(int(cx)*16+4, world.FlatSurfaceY, 4)
	}

	// Verify chunk (0, 0) was evicted from the cache.
	if cache.IsChunkLoaded(0, 0) {
		t.Fatal("expected chunk (0,0) to be evicted from LRU cache")
	}

	// Verify RAM freed: live entities removed, tracker state cleaned, hydrated bit cleared.
	if got := srv.Entities().Count(); got != 0 {
		t.Fatalf("live entities after eviction = %d, want 0 (RAM freed)", got)
	}
	if srv.IsChunkHydrated(world.DimensionOverworld, 0, 0) {
		t.Fatal("expected chunk (0,0) hydration bit to be cleared on eviction")
	}
	tr.mu.Lock()
	_, wolfTracked := tr.mobStates[wolfID]
	_, sheepTracked := tr.mobStates[sheepID]
	tr.mu.Unlock()
	if wolfTracked || sheepTracked {
		t.Fatalf("expected evicted mob tracker states to be cleaned up (wolf=%v, sheep=%v)", wolfTracked, sheepTracked)
	}

	// Verify entities/r.0.0.mca was created and contains all 3 mobs + preserved falling_block.
	mcaPath := filepath.Join(worldDir, "entities", "r.0.0.mca")
	if _, err := os.Stat(mcaPath); err != nil {
		t.Fatalf("expected %s to exist after eviction: %v", mcaPath, err)
	}
	savedComps, found, err := store.LoadChunkEntitiesNBT(0, 0)
	if err != nil || !found {
		t.Fatalf("LoadChunkEntitiesNBT(0,0): found=%v err=%v", found, err)
	}
	if len(savedComps) != 4 {
		t.Fatalf("saved entity compounds = %d, want 4 (3 mobs + 1 preserved falling_block)", len(savedComps))
	}
	hasFB := false
	for i := range savedComps {
		if _, isFB := world.DecodeFallingBlockEntityNBT(&savedComps[i]); isFB {
			hasFB = true
		}
	}
	if !hasFB {
		t.Fatal("expected pre-existing falling_block entity to be preserved during chunk eviction flush")
	}

	// 4. Reload chunk (0, 0) and hydrate it -> exact same mobs must come back!
	_ = cache.GetBlock(4, world.FlatSurfaceY, 4)
	if !cache.IsChunkLoaded(0, 0) {
		t.Fatal("expected chunk (0,0) to be reloaded")
	}
	if !srv.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, nil) {
		t.Fatal("expected HydrateLoadedChunk(0,0) after reload to return true")
	}

	if got := srv.Entities().Count(); got != 3 {
		t.Fatalf("live entities after reload rehydration = %d, want 3", got)
	}

	// Verify zero duplication on repeated rehydration or hydration calls.
	if dup := srv.RehydrateEvictedChunkEntities(world.DimensionOverworld, 0, 0); dup != 0 {
		t.Fatalf("repeat RehydrateEvictedChunkEntities spawned %d duplicates, want 0", dup)
	}
	if srv.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, nil) {
		t.Fatal("repeat HydrateLoadedChunk should be idempotent and return false")
	}
	if got := srv.Entities().Count(); got != 3 {
		t.Fatalf("live entities after repeat checks = %d, want 3", got)
	}

	// Verify exact UUID, custom name, health, tamed state, collar, variant, sheep wool.
	byUUID := make(map[[16]byte]world.Entity)
	for _, e := range srv.Entities().All() {
		byUUID[e.UUID] = e
	}

	reWolf, ok := byUUID[wolfUUID]
	if !ok {
		t.Fatalf("rehydrated wolf with exact UUID %x not found", wolfUUID)
	}
	if got := srv.GetMobCustomName2612(reWolf.ID); got != "Buddy" {
		t.Errorf("rehydrated wolf CustomName = %q, want %q", got, "Buddy")
	}
	if !srv.GetMobCustomNameVisible2612(reWolf.ID) {
		t.Errorf("rehydrated wolf CustomNameVisible = false, want true")
	}
	if reWolf.Health != 17.5 {
		t.Errorf("rehydrated wolf Health = %v, want 17.5", reWolf.Health)
	}
	if tst, ok := srv.GetTamedMobState(reWolf.ID); !ok || !tst.Tamed || !tst.Sitting || tst.OwnerUUID != ownerUUID || tst.CollarColor != 11 {
		t.Errorf("rehydrated wolf tamed state mismatch: ok=%v state=%+v", ok, tst)
	}
	if got := srv.WolfVariant(reWolf.ID); got != "minecraft:ashen" {
		t.Errorf("rehydrated wolf variant = %q, want minecraft:ashen", got)
	}

	reSheep, ok := byUUID[sheepUUID]
	if !ok {
		t.Fatalf("rehydrated sheep with exact UUID %x not found", sheepUUID)
	}
	if got := srv.GetMobCustomName2612(reSheep.ID); got != "Woolly" {
		t.Errorf("rehydrated sheep CustomName = %q, want %q", got, "Woolly")
	}
	if reSheep.Health != 6.0 {
		t.Errorf("rehydrated sheep Health = %v, want 6.0", reSheep.Health)
	}
	if got := srv.SheepColor(reSheep.ID); got != 10 {
		t.Errorf("rehydrated sheep color = %d, want 10", got)
	}
	if !srv.IsSheepSheared(reSheep.ID) {
		t.Errorf("rehydrated sheep sheared = false, want true")
	}

	if _, ok := byUUID[pigUUID]; !ok {
		t.Fatalf("rehydrated pig with exact UUID %x not found", pigUUID)
	}
}

func TestChunkEntityEvictionNetherAndEndDimensions(t *testing.T) {
	worldDir := t.TempDir()
	store, err := world.NewStoreForSeed(worldDir, 777)
	if err != nil {
		t.Fatalf("NewStoreForSeed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const maxChunks = 3
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.MaxCachedChunks = maxChunks
	cfg.CompressionThreshold = -1

	owCache := world.NewCacheWithLimit(-1, world.GenerateFlat, store, maxChunks)
	srv, err := NewWithCacheAndStore(cfg, owCache, store)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	for _, tc := range []struct {
		dim       string
		mobType   string
		subDir    string
		customTag string
	}{
		{world.DimensionNether, MobTypeBlaze, "DIM-1", "NetherBlaze"},
		{world.DimensionEnd, MobTypeEnderman, "DIM1", "EndWanderer"},
	} {
		dimStore, err := store.DimensionStore(tc.dim)
		if err != nil {
			t.Fatalf("DimensionStore(%s): %v", tc.dim, err)
		}
		dimCache := world.NewCacheWithLimit(-1, world.GenerateFlat, dimStore, maxChunks)
		ds := srv.dimState()
		ds.mu.Lock()
		ds.caches[tc.dim] = dimCache
		ds.mu.Unlock()

		// Load & hydrate chunk (0, 0) in this dimension (automatically hooks SetOnChunkEvict).
		_ = dimCache.GetBlock(4, 10, 4)
		if !srv.HydrateLoadedChunk(tc.dim, 0, 0, nil) {
			t.Fatalf("HydrateLoadedChunk(%s, 0, 0) returned false", tc.dim)
		}
		if !dimCache.HasOnChunkEvict() {
			t.Fatalf("expected %s cache to have chunk eviction hook attached", tc.dim)
		}

		id, err := srv.SpawnMobInDimension(tc.dim, 6.5, 12.0, 6.5, tc.mobType)
		if err != nil {
			t.Fatalf("spawn %s in %s: %v", tc.mobType, tc.dim, err)
		}
		srv.SetMobCustomName2612(id, tc.customTag)
		ent := srv.Entities().Get(id)
		if ent == nil {
			t.Fatalf("missing spawned entity in %s", tc.dim)
		}
		origUUID := ent.UUID

		// Evict chunk (0, 0) in this dimension.
		for cx := int32(1); cx <= maxChunks+3; cx++ {
			_ = dimCache.GetBlock(int(cx)*16+4, 10, 4)
		}
		if dimCache.IsChunkLoaded(0, 0) {
			t.Fatalf("expected %s chunk (0,0) to be evicted", tc.dim)
		}
		if srv.Entities().Get(id) != nil {
			t.Fatalf("expected %s entity to be removed from RAM after eviction", tc.dim)
		}

		mcaPath := filepath.Join(worldDir, tc.subDir, "entities", "r.0.0.mca")
		if _, err := os.Stat(mcaPath); err != nil {
			t.Fatalf("expected %s to exist: %v", mcaPath, err)
		}

		// Reload chunk (0, 0) and hydrate -> entity returns with exact UUID & custom name.
		_ = dimCache.GetBlock(4, 10, 4)
		if !srv.HydrateLoadedChunk(tc.dim, 0, 0, nil) {
			t.Fatalf("expected reload HydrateLoadedChunk(%s, 0, 0) to return true", tc.dim)
		}
		found := false
		for _, e := range srv.Entities().All() {
			if e.UUID == origUUID && e.EffectiveDimension() == tc.dim {
				found = true
				if got := srv.GetMobCustomName2612(e.ID); got != tc.customTag {
					t.Errorf("%s rehydrated CustomName = %q, want %q", tc.dim, got, tc.customTag)
				}
			}
		}
		if !found {
			t.Fatalf("expected rehydrated entity %x in %s", origUUID, tc.dim)
		}
	}
}

func TestChunkEntityEvictionNoDuplicateAfterStartupLoad(t *testing.T) {
	worldDir := t.TempDir()

	// Session 1: spawn a cow in chunk (0,0) and SaveAll to Anvil.
	store1, err := world.NewStoreForSeed(worldDir, 99)
	if err != nil {
		t.Fatalf("NewStoreForSeed(1): %v", err)
	}
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.MaxCachedChunks = 8
	cfg.CompressionThreshold = -1
	srv1, err := NewWithCacheAndStore(cfg, world.NewCacheWithLimit(-1, world.GenerateFlat, store1, 8), store1)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore(1): %v", err)
	}
	cowID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 4.5, float64(world.FlatSurfaceY+1), 4.5, MobTypeCow)
	if err != nil {
		t.Fatalf("spawn cow: %v", err)
	}
	srv1.SetMobCustomName2612(cowID, "Bessie")
	origUUID := srv1.Entities().Get(cowID).UUID
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("SaveAll: %v", err)
	}
	srv1.Close()
	_ = store1.Close()

	// Session 2: startup automatically runs LoadWorldEntitiesFromAnvil().
	// Hydrating chunk (0,0) afterwards must NOT spawn a duplicate!
	store2, err := world.NewStoreForSeed(worldDir, 99)
	if err != nil {
		t.Fatalf("NewStoreForSeed(2): %v", err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	cache2 := world.NewCacheWithLimit(-1, world.GenerateFlat, store2, 8)
	srv2, err := NewWithCacheAndStore(cfg, cache2, store2)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore(2): %v", err)
	}
	t.Cleanup(func() { srv2.Close() })

	if got := srv2.Entities().Count(); got != 1 {
		t.Fatalf("entities after startup load = %d, want 1", got)
	}

	_ = cache2.GetBlock(4, world.FlatSurfaceY, 4)
	if !srv2.HydrateLoadedChunk(world.DimensionOverworld, 0, 0, nil) {
		t.Fatal("expected initial HydrateLoadedChunk on session 2 to return true")
	}
	if got := srv2.Entities().Count(); got != 1 {
		t.Fatalf("entities after HydrateLoadedChunk = %d, want 1 (zero duplication)", got)
	}
	all := srv2.Entities().All()
	if all[0].UUID != origUUID {
		t.Fatalf("UUID mismatch: got %x, want %x", all[0].UUID, origUUID)
	}
}

func TestServerNewAppliesLevelTypeAndGeneratorSettings(t *testing.T) {
	// 1. Flat preset via JSON generator-settings.
	cfgFlat := DefaultConfig()
	cfgFlat.WorldDir = ""
	cfgFlat.LevelType = "minecraft:flat"
	cfgFlat.GeneratorSettings = `{"biome":"minecraft:desert","layers":[{"block":"minecraft:bedrock","height":1},{"block":"minecraft:sandstone","height":2}]}`
	srvFlat, err := New(cfgFlat)
	if err != nil {
		t.Fatalf("New(flat): %v", err)
	}
	t.Cleanup(func() { srvFlat.Close() })

	sandstoneID, ok := world.DefaultBlockStateID("minecraft:sandstone")
	if !ok {
		t.Fatal("missing sandstone state")
	}
	if got := srvFlat.Chunks().GetBlock(0, world.MinY, 0); got != world.StateBedrock {
		t.Fatalf("flat server Y=%d = %s, want bedrock", world.MinY, world.BlockName(got))
	}
	if got := srvFlat.Chunks().GetBlock(0, world.MinY+2, 0); got != sandstoneID {
		t.Fatalf("flat server Y=%d = %s, want sandstone", world.MinY+2, world.BlockName(got))
	}
	if got := srvFlat.Chunks().GetBlock(0, world.MinY+3, 0); got != world.StateAir {
		t.Fatalf("flat server Y=%d = %s, want air", world.MinY+3, world.BlockName(got))
	}

	// 2. Debug all block states preset.
	cfgDebug := DefaultConfig()
	cfgDebug.WorldDir = ""
	cfgDebug.LevelType = "minecraft:debug_all_block_states"
	srvDebug, err := New(cfgDebug)
	if err != nil {
		t.Fatalf("New(debug): %v", err)
	}
	t.Cleanup(func() { srvDebug.Close() })

	barrierID, ok := world.DefaultBlockStateID("minecraft:barrier")
	if !ok {
		t.Fatal("missing barrier state")
	}
	if got := srvDebug.Chunks().GetBlock(1, world.DebugBarrierY, 1); got != barrierID {
		t.Fatalf("debug server Y=%d = %s, want barrier", world.DebugBarrierY, world.BlockName(got))
	}
	wantState, has := world.DebugBlockStateAt(3, 1)
	if !has {
		t.Fatal("expected DebugBlockStateAt(3,1)")
	}
	if got := srvDebug.Chunks().GetBlock(3, world.DebugBlockStatesY, 1); got != wantState {
		t.Fatalf("debug server (3,%d,1) = %d, want %d", world.DebugBlockStatesY, got, wantState)
	}
}
