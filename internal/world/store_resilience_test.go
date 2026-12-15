package world

import (
	"bytes"
	"encoding/binary"
	"errors"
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
	rf.mu.Lock()
	rf.onSync = func() error {
		syncCalls.Add(1)
		return nil
	}
	rf.nowUnix = func() uint32 { return fixedTS }
	rf.mu.Unlock()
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

// TestRegionCrashRecoveryAndSyncChunkWritesToggle verifies:
//  1. A crash/error on the 1st fsync (after payload write, before header) leaves
//     the previous chunk readable and intact.
//  2. A crash/error on the 2nd fsync (after header write) keeps both old and new
//     sectors pinned so subsequent writes cannot overwrite them.
//  3. SyncChunkWrites=false performs 0 fsyncs per write, pins oldLoc in
//     pendingRelease until Sync(), and releases them once Sync() succeeds.
func TestRegionCrashRecoveryAndSyncChunkWritesToggle(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	v1 := bytes.Repeat([]byte("version-1-data-"), 40)
	if err := rf.WriteChunk(0, 0, v1); err != nil {
		t.Fatalf("WriteChunk v1: %v", err)
	}
	origLoc := rf.offsets[locationIndex(0, 0)]

	// 1. Inject failure on 1st fsync (payload sync): header must remain untouched.
	errInjected := errors.New("injected fsync failure")
	rf.mu.Lock()
	rf.onSync = func() error { return errInjected }
	rf.mu.Unlock()

	v2 := bytes.Repeat([]byte("version-2-data-"), 40)
	if err := rf.WriteChunk(0, 0, v2); !errors.Is(err, errInjected) {
		t.Fatalf("WriteChunk v2 err = %v, want %v", err, errInjected)
	}
	if rf.offsets[locationIndex(0, 0)] != origLoc {
		t.Fatalf("header offset changed after 1st fsync failure")
	}
	got, err := rf.ReadChunk(0, 0)
	if err != nil {
		t.Fatalf("ReadChunk after 1st fsync failure: %v", err)
	}
	if !bytes.Equal(got, v1) {
		t.Fatalf("chunk content corrupted after 1st fsync failure")
	}

	// 2. Inject failure on 2nd fsync (header sync): both old and new sectors must stay pinned.
	var calls int
	rf.mu.Lock()
	rf.onSync = func() error {
		calls++
		if calls == 2 {
			return errInjected
		}
		return nil
	}
	rf.mu.Unlock()
	if err := rf.WriteChunk(0, 0, v2); !errors.Is(err, errInjected) {
		t.Fatalf("WriteChunk v2 (2nd sync fail) err = %v, want %v", err, errInjected)
	}
	// Restore healthy sync and verify old sector refcount stayed > 0.
	origSec := int(origLoc >> 8)
	rf.mu.RLock()
	origRef := rf.sectorRefs[origSec]
	rf.mu.RUnlock()
	if origRef == 0 {
		t.Fatalf("old sector %d was released despite 2nd fsync failure", origSec)
	}

	// 3. SyncChunkWrites=false: 0 fsyncs per write, oldLoc pinned in pendingRelease until Sync().
	var asyncSyncCount atomic.Int32
	rf.mu.Lock()
	rf.onSync = func() error {
		asyncSyncCount.Add(1)
		return nil
	}
	rf.mu.Unlock()
	rf.SetSyncWrites(false)

	for i := 0; i < 6; i++ {
		payload := bytes.Repeat([]byte{byte('a' + i)}, 3000)
		if err := rf.WriteChunk(1, 0, payload); err != nil {
			t.Fatalf("async WriteChunk iter %d: %v", i, err)
		}
	}
	if got := asyncSyncCount.Load(); got != 0 {
		t.Fatalf("SyncChunkWrites=false called fsync %d times before Sync(), want 0", got)
	}
	rf.mu.RLock()
	pendingBefore := len(rf.pendingRelease)
	rf.mu.RUnlock()
	if pendingBefore < 5 {
		t.Fatalf("expected >=5 pinned pendingRelease entries before Sync(), got %d", pendingBefore)
	}
	if err := rf.Sync(); err != nil {
		t.Fatalf("rf.Sync: %v", err)
	}
	if got := asyncSyncCount.Load(); got != 1 {
		t.Fatalf("rf.Sync called fsync %d times, want 1", got)
	}
	rf.mu.RLock()
	pendingAfter := len(rf.pendingRelease)
	rf.mu.RUnlock()
	if pendingAfter != 0 {
		t.Fatalf("expected 0 pendingRelease after Sync(), got %d", pendingAfter)
	}
}

// TestZlibInflateZipBombRejected verifies that both ReadChunk and readChunkInto
// reject a highly compressible payload that expands beyond maxChunkDecompressedBytes.
func TestZlibInflateZipBombRejected(t *testing.T) {
	// 17 MiB of zeros compresses to ~17 KiB (5 Anvil sectors) but exceeds the 16 MiB cap.
	bomb := make([]byte, maxChunkDecompressedBytes+1024*1024)
	compressed, err := zlibDeflate(bomb)
	if err != nil {
		t.Fatalf("zlibDeflate bomb: %v", err)
	}
	if _, err := zlibInflate(compressed); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("zlibInflate bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}

	// Write the crafted compressed record directly into a RegionFile .mca and test ReadChunk + readChunkInto.
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	totalLen := 5 + len(compressed)
	sectorsNeeded := (totalLen + sectorSize - 1) / sectorSize
	rec := make([]byte, sectorsNeeded*sectorSize)
	binary.BigEndian.PutUint32(rec[:4], uint32(1+len(compressed)))
	rec[4] = compressionZlib
	copy(rec[5:], compressed)

	rf.mu.Lock()
	if _, err := rf.f.WriteAt(rec, int64(headerSectors)*sectorSize); err != nil {
		rf.mu.Unlock()
		t.Fatalf("WriteAt bomb: %v", err)
	}
	loc := uint32(headerSectors<<8) | uint32(sectorsNeeded)
	rf.offsets[locationIndex(0, 0)] = loc
	if err := rf.writeTablesLocked(); err != nil {
		rf.mu.Unlock()
		t.Fatalf("writeTablesLocked: %v", err)
	}
	rf.mu.Unlock()

	if _, err := rf.ReadChunk(0, 0); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("RegionFile.ReadChunk bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}
	var dst bytes.Buffer
	if err := rf.readChunkInto(0, 0, &dst); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("RegionFile.readChunkInto bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}
}
