package world

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"regionio/internal/nbt"
)

// TestStoreSharedLRUFDCapAcross320Regions verifies that opening/writing/reading
// across >300 distinct regions (spanning Overworld chunk, entity, POI, plus
// Nether & End dimension stores) strictly respects the shared LRU FD cap and
// preserves every chunk across eviction and reopen.
func TestStoreSharedLRUFDCapAcross320Regions(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	const fdCap = 32
	store.SetMaxOpenRegions(fdCap)
	// Disable per-chunk fsync so creating 320 region files stays fast on disk.
	store.SetSyncChunkWrites(false)

	netherStore, err := store.DimensionStore(DimensionNether)
	if err != nil {
		t.Fatalf("DimensionStore(nether): %v", err)
	}
	endStore, err := store.DimensionStore(DimensionEnd)
	if err != nil {
		t.Fatalf("DimensionStore(end): %v", err)
	}

	// Write 310 distinct Overworld regions + 10 Nether + 10 End + 10 entity + 10 POI = 350 .mca files.
	const overworldRegions = 310
	for r := 0; r < overworldRegions; r++ {
		cx := int32(r * 32)
		ch := NewChunk(cx, 0, BiomePlains)
		ch.SetBlock(0, SeaLevel, 0, StateStone)
		if err := store.SaveChunk(ch); err != nil {
			t.Fatalf("SaveChunk region %d: %v", r, err)
		}
		if open := store.OpenRegionCount(); open > fdCap {
			t.Fatalf("after region %d: OpenRegionCount=%d exceeds cap %d", r, open, fdCap)
		}
	}
	for r := 0; r < 10; r++ {
		cx := int32(r * 32)
		nc := NewDimensionChunk(cx, 0, BiomePlains, NetherDimensionType)
		nc.SetBlock(1, 64, 1, StateBedrock)
		if err := netherStore.SaveChunk(nc); err != nil {
			t.Fatalf("nether SaveChunk %d: %v", r, err)
		}
		ec := NewDimensionChunk(cx, 0, BiomePlains, EndDimensionType)
		ec.SetBlock(2, 64, 2, StateStone)
		if err := endStore.SaveChunk(ec); err != nil {
			t.Fatalf("end SaveChunk %d: %v", r, err)
		}
		ent := nbt.NewCompound()
		ent.Set("id", nbt.String("minecraft:pig"))
		if err := store.SaveChunkEntitiesNBT(cx, 0, []nbt.Compound{*ent}); err != nil {
			t.Fatalf("SaveChunkEntitiesNBT %d: %v", r, err)
		}
		if err := store.SaveChunkPOIs(cx, 0, []POIRecord{{X: int32(r * 512), Y: 64, Z: 0, Type: "minecraft:home", FreeTickets: 1}}); err != nil {
			t.Fatalf("SaveChunkPOIs %d: %v", r, err)
		}
		if open := store.OpenRegionCount(); open > fdCap {
			t.Fatalf("after dim/ent/poi region %d: OpenRegionCount=%d exceeds cap %d", r, open, fdCap)
		}
	}

	if err := store.Sync(); err != nil {
		t.Fatalf("store.Sync: %v", err)
	}

	// Concurrent reads across evicted cold regions must never hit closed handles
	// or exceed the cap once goroutines settle.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := g; r < overworldRegions; r += 4 {
				cx := int32(r * 32)
				ch, err := store.LoadChunk(cx, 0)
				if err != nil {
					t.Errorf("LoadChunk(%d,0): %v", cx, err)
					return
				}
				if got := ch.GetBlock(0, SeaLevel, 0); got != StateStone {
					t.Errorf("chunk (%d,0) block=%d want StateStone", cx, got)
					return
				}
			}
		}()
	}
	wg.Wait()

	if open := store.OpenRegionCount(); open > fdCap {
		t.Fatalf("post-read OpenRegionCount=%d exceeds cap %d", open, fdCap)
	}
}

// TestRegionBatchFsyncCountAndTimestamps verifies that flushing N dirty chunks
// in one region via Cache.flushDirty executes only 2 fsync calls (payload +
// header) when SyncChunkWrites=true and writes valid Unix timestamps into the
// header [4096:8192] table that persist across reopen.
func TestRegionBatchFsyncCountAndTimestamps(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	store.SetSyncChunkWrites(true)

	// Open region (0,0) and attach an fsync counter before flushing a batch.
	rf, release, err := store.acquireRegion(0, 0)
	if err != nil {
		t.Fatalf("acquireRegion: %v", err)
	}
	var syncCalls atomic.Int32
	const fixedTS uint32 = 1797123456
	rf.SetSyncHook(func() error {
		syncCalls.Add(1)
		return nil
	})
	rf.SetClockHook(func() uint32 { return fixedTS })
	release()

	cache := NewCacheWithStore(-1, func(cx, cz int32) *Chunk {
		return NewChunk(cx, cz, BiomePlains)
	}, store)
	defer cache.Close()

	// Dirty 16 chunks all inside region (0,0).
	for cx := int32(0); cx < 16; cx++ {
		if !cache.SetBlock(int(cx*16), SeaLevel, 0, StateStone) {
			t.Fatalf("SetBlock chunk (%d,0) failed", cx)
		}
	}
	if err := cache.flushDirty(); err != nil {
		t.Fatalf("flushDirty: %v", err)
	}

	if got := syncCalls.Load(); got != 2 {
		t.Fatalf("batched 16-chunk region flush called fsync %d times, want 2", got)
	}

	// Verify in-memory and on-disk Unix timestamps in header [4096:8192].
	for cx := 0; cx < 16; cx++ {
		if got := rf.Timestamp(cx, 0); got != fixedTS {
			t.Fatalf("rf.Timestamp(%d,0) = %d, want %d", cx, got, fixedTS)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	// Reopen directly from disk and verify timestamps survived in [4096:8192].
	reopened, err := OpenRegion(filepath.Join(dir, "region"), 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion reopen: %v", err)
	}
	defer reopened.Close()
	for cx := 0; cx < 16; cx++ {
		if got := reopened.Timestamp(cx, 0); got != fixedTS {
			t.Fatalf("reopened Timestamp(%d,0) = %d, want %d", cx, got, fixedTS)
		}
	}

	// Also verify default clock writes real current Unix seconds.
	before := uint32(time.Now().Unix())
	if err := reopened.WriteChunk(20, 0, []byte("hello-ts")); err != nil {
		t.Fatalf("WriteChunk(20,0): %v", err)
	}
	after := uint32(time.Now().Unix())
	gotTS := reopened.Timestamp(20, 0)
	if gotTS < before || gotTS > after+1 {
		t.Fatalf("default Timestamp(20,0) = %d, want in [%d,%d]", gotTS, before, after+1)
	}
}
