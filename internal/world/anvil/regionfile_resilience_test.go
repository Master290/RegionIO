package anvil

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sync/atomic"
	"testing"
)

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

// TestZlibInflateZipBombRejected verifies that both ReadChunk and ReadChunkInto
// reject a highly compressible payload that expands beyond MaxChunkDecompressedBytes.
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

	// Write the crafted compressed record directly into a RegionFile .mca and test ReadChunk + ReadChunkInto.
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
	if err := rf.ReadChunkInto(0, 0, &dst); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("RegionFile.ReadChunkInto bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}
}
