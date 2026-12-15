package anvil

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"math/rand"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// makeIncompressiblePayload builds deterministic pseudo-random bytes of size n
// whose zlib-compressed stream stays >= n bytes, reliably exceeding the 255-sector
// (1,044,480 byte) inline Anvil limit when n > 1,050,000.
func makeIncompressiblePayload(seed int64, n int) []byte {
	rng := rand.New(rand.NewSource(seed))
	buf := make([]byte, n)
	for i := 0; i+8 <= n; i += 8 {
		binary.LittleEndian.PutUint64(buf[i:], rng.Uint64())
	}
	for i := (n / 8) * 8; i < n; i++ {
		buf[i] = byte(rng.Intn(256))
	}
	return buf
}

func assertNoMCCTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".mcc.tmp") {
			t.Fatalf("unexpected leftover temp file %q in %s", e.Name(), dir)
		}
	}
}

func writeRawMCARecord(t *testing.T, rf *RegionFile, localX, localZ int, compByte byte, payload []byte) {
	t.Helper()
	totalLen := 5 + len(payload)
	sectorsNeeded := (totalLen + sectorSize - 1) / sectorSize
	rec := make([]byte, sectorsNeeded*sectorSize)
	binary.BigEndian.PutUint32(rec[:4], uint32(1+len(payload)))
	rec[4] = compByte
	copy(rec[5:], payload)

	rf.mu.Lock()
	defer rf.mu.Unlock()
	if len(rf.sectorRefs) < headerSectors {
		rf.initSectorRefsLocked(rf.endSectorLocked())
	}
	offset := rf.findFreeSectorsLocked(sectorsNeeded)
	if _, err := rf.f.WriteAt(rec, int64(offset)*sectorSize); err != nil {
		t.Fatalf("WriteAt raw record: %v", err)
	}
	rf.markSectorsUsedLocked(offset, sectorsNeeded)
	idx := locationIndex(localX, localZ)
	rf.offsets[idx] = uint32(offset<<8) | uint32(sectorsNeeded)
	rf.timestamps[idx] = rf.currentUnixTimestampLocked()
	if err := rf.writeTablesLocked(); err != nil {
		t.Fatalf("writeTablesLocked: %v", err)
	}
}

// TestRegionFileMCCRoundTripAndNegativeCoords verifies that oversized payloads
// (>255 sectors / >1 MiB compressed) are written atomically to c.<cx>.<cz>.mcc
// with a 1-sector external marker (comp = 2|0x80) inside .mca, work for both
// positive and negative region coordinates, and survive reopen.
func TestRegionFileMCCRoundTripAndNegativeCoords(t *testing.T) {
	dir := t.TempDir()
	bigPos := makeIncompressiblePayload(101, 1100*1024)
	bigNeg := makeIncompressiblePayload(202, 1080*1024)

	// 1. Positive region (0, 0), local (3, 5) -> world (3, 5) -> c.3.5.mcc
	rfPos, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion(0,0): %v", err)
	}
	var dirSyncs atomic.Int32
	rfPos.mu.Lock()
	rfPos.onDirSync = func(string) error {
		dirSyncs.Add(1)
		return nil
	}
	rfPos.mu.Unlock()

	if err := rfPos.WriteChunk(3, 5, bigPos); err != nil {
		rfPos.Close()
		t.Fatalf("WriteChunk oversized (3,5): %v", err)
	}
	if dirSyncs.Load() == 0 {
		rfPos.Close()
		t.Fatalf("expected dir fsync on external .mcc write with SyncChunkWrites=true")
	}

	// Verify .mcc file exists with vanilla naming and raw zlib stream (no 5-byte prefix).
	mccPos := ExternalChunkPath(dir, 3, 5)
	mccBytes, err := os.ReadFile(mccPos)
	if err != nil {
		rfPos.Close()
		t.Fatalf("expected external file %s: %v", mccPos, err)
	}
	inflated, err := zlibInflate(mccBytes)
	if err != nil || !bytes.Equal(inflated, bigPos) {
		rfPos.Close()
		t.Fatalf("external .mcc is not valid raw zlib stream matching payload: err=%v len=%d", err, len(inflated))
	}

	// Verify .mca slot is 1 sector, length=1, comp=2|0x80 (130), and timestamp > 0.
	loc := rfPos.offsets[locationIndex(3, 5)]
	if secCount := loc & 0xFF; secCount != 1 {
		rfPos.Close()
		t.Fatalf("external marker sector count = %d, want 1", secCount)
	}
	if ts := rfPos.Timestamp(3, 5); ts == 0 {
		rfPos.Close()
		t.Fatalf("expected non-zero Unix timestamp for external chunk")
	}
	var recBuf bytes.Buffer
	recLen, err := rfPos.readRecord(3, 5, &recBuf)
	if err != nil {
		rfPos.Close()
		t.Fatalf("readRecord: %v", err)
	}
	if recLen != 1 || recBuf.Bytes()[4] != (compressionZlib|compressionExternalFlag) {
		rfPos.Close()
		t.Fatalf("marker record len=%d comp=%d, want len=1 comp=%d", recLen, recBuf.Bytes()[4], compressionZlib|compressionExternalFlag)
	}

	// Round-trip via ReadChunk and readChunkInto before and after reopen.
	got, err := rfPos.ReadChunk(3, 5)
	if err != nil || !bytes.Equal(got, bigPos) {
		rfPos.Close()
		t.Fatalf("ReadChunk(3,5) mismatch: err=%v len=%d", err, len(got))
	}
	if err := rfPos.Close(); err != nil {
		t.Fatalf("rfPos.Close: %v", err)
	}

	reopened, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("reopen (0,0): %v", err)
	}
	defer reopened.Close()
	var into bytes.Buffer
	if err := reopened.readChunkInto(3, 5, &into); err != nil || !bytes.Equal(into.Bytes(), bigPos) {
		t.Fatalf("reopened readChunkInto(3,5) mismatch: err=%v len=%d", err, into.Len())
	}

	// 2. Negative region (-1, -1), local (31, 30) -> world (-1, -2) -> c.-1.-2.mcc
	rfNeg, err := OpenRegion(dir, -1, -1)
	if err != nil {
		t.Fatalf("OpenRegion(-1,-1): %v", err)
	}
	defer rfNeg.Close()
	if err := rfNeg.WriteChunk(31, 30, bigNeg); err != nil {
		t.Fatalf("WriteChunk oversized (-1,-2): %v", err)
	}
	mccNeg := ExternalChunkPath(dir, -1, -2)
	if _, err := os.Stat(mccNeg); err != nil {
		t.Fatalf("expected negative-coord external file %s: %v", mccNeg, err)
	}
	gotNeg, err := rfNeg.ReadChunk(31, 30)
	if err != nil || !bytes.Equal(gotNeg, bigNeg) {
		t.Fatalf("ReadChunk(-1,-2) mismatch: err=%v len=%d", err, len(gotNeg))
	}
	assertNoMCCTempFiles(t, dir)
}

// TestRegionFileMCAToMCCToMCATransitionAndCleanup exercises .mca -> .mcc -> .mca
// and DeleteChunk with both SyncChunkWrites=true and SyncChunkWrites=false,
// including reopening the region before shrinking back to .mca.
func TestRegionFileMCAToMCCToMCATransitionAndCleanup(t *testing.T) {
	dir := t.TempDir()
	small1 := []byte("small-inline-v1")
	small2 := []byte("small-inline-v2-after-mcc")
	big1 := makeIncompressiblePayload(303, 1080*1024)
	big2 := makeIncompressiblePayload(404, 1090*1024)

	mccPath := ExternalChunkPath(dir, 4, 6)

	// Phase 1: SyncChunkWrites=true: .mca -> .mcc -> reopen -> .mca (must remove .mcc).
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	if err := rf.WriteChunk(4, 6, small1); err != nil {
		t.Fatalf("WriteChunk small1: %v", err)
	}
	if _, err := os.Stat(mccPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected .mcc for small chunk: %v", err)
	}
	if err := rf.WriteChunk(4, 6, big1); err != nil {
		t.Fatalf("WriteChunk big1: %v", err)
	}
	if _, err := os.Stat(mccPath); err != nil {
		t.Fatalf("expected .mcc after oversized write: %v", err)
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen (in-memory external[] bitmap starts false) and overwrite back to inline .mca.
	rf, err = OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := rf.WriteChunk(4, 6, small2); err != nil {
		t.Fatalf("WriteChunk small2: %v", err)
	}
	if _, err := os.Stat(mccPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .mcc was not removed after .mcc -> .mca transition: err=%v", err)
	}
	got, err := rf.ReadChunk(4, 6)
	if err != nil || !bytes.Equal(got, small2) {
		t.Fatalf("ReadChunk after shrink mismatch: err=%v got=%q", err, got)
	}

	// Phase 2: DeleteChunk removes external .mcc after fsync.
	if err := rf.WriteChunk(4, 6, big1); err != nil {
		t.Fatalf("WriteChunk big1 again: %v", err)
	}
	if _, err := os.Stat(mccPath); err != nil {
		t.Fatalf("expected .mcc before DeleteChunk: %v", err)
	}
	if err := rf.DeleteChunk(4, 6); err != nil {
		t.Fatalf("DeleteChunk: %v", err)
	}
	if _, err := os.Stat(mccPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .mcc remained after DeleteChunk: err=%v", err)
	}
	if _, err := rf.ReadChunk(4, 6); !errors.Is(err, ErrChunkNotFound) {
		t.Fatalf("ReadChunk after DeleteChunk err=%v, want ErrChunkNotFound", err)
	}

	// Phase 3: SyncChunkWrites=false defers .mcc unlink until Sync().
	rf.SetSyncWrites(false)
	if err := rf.WriteChunk(4, 6, big1); err != nil {
		t.Fatalf("async WriteChunk big1: %v", err)
	}
	if err := rf.WriteChunk(4, 6, small2); err != nil {
		t.Fatalf("async WriteChunk small2: %v", err)
	}
	// Stale .mcc MUST still be on disk until Sync() durably flushes .mca.
	if _, err := os.Stat(mccPath); err != nil {
		t.Fatalf("SyncChunkWrites=false deleted .mcc prematurely before Sync(): %v", err)
	}
	if err := rf.Sync(); err != nil {
		t.Fatalf("rf.Sync: %v", err)
	}
	if _, err := os.Stat(mccPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .mcc remained after rf.Sync(): %v", err)
	}

	// Phase 4: SyncChunkWrites=false .mcc -> .mca -> .mcc before Sync():
	// Sync() must NOT delete the newly re-created .mcc!
	if err := rf.WriteChunk(4, 6, big1); err != nil {
		t.Fatalf("async big1: %v", err)
	}
	if err := rf.WriteChunk(4, 6, small1); err != nil {
		t.Fatalf("async small1: %v", err)
	}
	if err := rf.WriteChunk(4, 6, big2); err != nil {
		t.Fatalf("async big2: %v", err)
	}
	if err := rf.Sync(); err != nil {
		t.Fatalf("rf.Sync after re-grow: %v", err)
	}
	if _, err := os.Stat(mccPath); err != nil {
		t.Fatalf("new .mcc was mistakenly deleted by Sync(): %v", err)
	}
	got2, err := rf.ReadChunk(4, 6)
	if err != nil || !bytes.Equal(got2, big2) {
		t.Fatalf("ReadChunk big2 after async re-grow mismatch: err=%v len=%d", err, len(got2))
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	assertNoMCCTempFiles(t, dir)
}

// TestRegionFileMixedBatchWithMCCAndConcurrentReaders verifies mixed inline +
// external chunks in WriteChunksBatch (2 .mca fsyncs when SyncChunkWrites=true)
// and concurrent reads/writes under -race.
func TestRegionFileMixedBatchWithMCCAndConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	var mcaSyncs atomic.Int32
	rf.mu.Lock()
	rf.onSync = func() error {
		mcaSyncs.Add(1)
		return nil
	}
	rf.mu.Unlock()

	smallA := []byte("inline-chunk-A")
	smallB := []byte("inline-chunk-B")
	bigA := makeIncompressiblePayload(505, 1080*1024)
	bigB := makeIncompressiblePayload(606, 1085*1024)

	err = rf.WriteChunksBatch([]RegionChunkWrite{
		{LocalX: 0, LocalZ: 0, NBT: smallA},
		{LocalX: 1, LocalZ: 0, NBT: bigA},
		{LocalX: 2, LocalZ: 0, NBT: smallB},
		{LocalX: 3, LocalZ: 0, NBT: bigB},
	})
	if err != nil {
		t.Fatalf("WriteChunksBatch mixed: %v", err)
	}
	if got := mcaSyncs.Load(); got != 2 {
		t.Fatalf("mixed batch .mca fsync count = %d, want 2", got)
	}

	// Concurrent readers while a writer transitions (1,0) between .mcc and .mca.
	var wg sync.WaitGroup
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				got, err := rf.ReadChunk(3, 0)
				if err != nil || !bytes.Equal(got, bigB) {
					t.Errorf("concurrent ReadChunk(3,0): err=%v len=%d", err, len(got))
					return
				}
				got1, err := rf.ReadChunk(1, 0)
				if err != nil {
					t.Errorf("concurrent ReadChunk(1,0): %v", err)
					return
				}
				if !bytes.Equal(got1, bigA) && !bytes.Equal(got1, smallA) {
					t.Errorf("concurrent ReadChunk(1,0) observed torn payload len=%d", len(got1))
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			payload := smallA
			if i%2 == 1 {
				payload = bigA
			}
			if err := rf.WriteChunk(1, 0, payload); err != nil {
				t.Errorf("concurrent WriteChunk(1,0) iter %d: %v", i, err)
				return
			}
		}
	}()
	wg.Wait()
	assertNoMCCTempFiles(t, dir)
}

// TestRegionFileCodecsInlineAndExternal verifies reading Anvil codecs 1 (GZip),
// 2 (Zlib), and 3 (Uncompressed) for both inline (.mca) and external (.mcc)
// chunk records, plus rejection of unsupported codec IDs.
func TestRegionFileCodecsInlineAndExternal(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	plain := bytes.Repeat([]byte("vanilla-anvil-codec-test-payload-"), 200)

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	gzBytes := gzBuf.Bytes()

	zlBytes, err := zlibDeflate(plain)
	if err != nil {
		t.Fatalf("zlibDeflate: %v", err)
	}

	cases := []struct {
		name     string
		lx, lz   int
		comp     byte
		inline   []byte
		external []byte
	}{
		{"inline-gzip", 0, 0, compressionGzip, gzBytes, nil},
		{"inline-zlib", 1, 0, compressionZlib, zlBytes, nil},
		{"inline-uncompressed", 2, 0, compressionNone, plain, nil},
		{"external-gzip", 3, 0, compressionGzip | compressionExternalFlag, nil, gzBytes},
		{"external-zlib", 4, 0, compressionZlib | compressionExternalFlag, nil, zlBytes},
		{"external-uncompressed", 5, 0, compressionNone | compressionExternalFlag, nil, plain},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.external != nil {
				mcc := ExternalChunkPath(dir, int32(tc.lx), int32(tc.lz))
				if err := os.WriteFile(mcc, tc.external, 0o644); err != nil {
					t.Fatalf("WriteFile %s: %v", mcc, err)
				}
			}
			writeRawMCARecord(t, rf, tc.lx, tc.lz, tc.comp, tc.inline)

			got, err := rf.ReadChunk(tc.lx, tc.lz)
			if err != nil {
				t.Fatalf("ReadChunk: %v", err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("ReadChunk payload mismatch: got %d bytes, want %d", len(got), len(plain))
			}

			var into bytes.Buffer
			if err := rf.readChunkInto(tc.lx, tc.lz, &into); err != nil {
				t.Fatalf("readChunkInto: %v", err)
			}
			if !bytes.Equal(into.Bytes(), plain) {
				t.Fatalf("readChunkInto payload mismatch")
			}
		})
	}

	// Unsupported codec IDs (inline and external) must be rejected cleanly.
	for i, badComp := range []byte{0, 4, 128, 132} {
		lx := 10 + i
		writeRawMCARecord(t, rf, lx, 0, badComp, []byte{1, 2, 3})
		if _, err := rf.ReadChunk(lx, 0); err == nil {
			t.Fatalf("ReadChunk accepted unsupported compression type %d", badComp)
		}
	}
}

// TestRegionFileMCCCorruptOversizedAndCrashRecovery verifies error handling for
// missing/corrupt/oversized/zip-bomb .mcc files and crash recovery during both
// .mca -> .mcc upgrades and .mcc -> .mca downgrades.
func TestRegionFileMCCCorruptOversizedAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatalf("OpenRegion: %v", err)
	}
	defer rf.Close()

	// 1. Missing external .mcc file -> wraps os.ErrNotExist.
	writeRawMCARecord(t, rf, 0, 0, compressionZlib|compressionExternalFlag, nil)
	if _, err := rf.ReadChunk(0, 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing .mcc err = %v, want os.ErrNotExist", err)
	}

	// 2. Corrupt zlib stream in external .mcc -> decode error.
	writeRawMCARecord(t, rf, 1, 0, compressionZlib|compressionExternalFlag, nil)
	if err := os.WriteFile(ExternalChunkPath(dir, 1, 0), []byte("not-a-zlib-stream"), 0o644); err != nil {
		t.Fatalf("write corrupt .mcc: %v", err)
	}
	if _, err := rf.ReadChunk(1, 0); err == nil {
		t.Fatalf("expected error reading corrupt external .mcc")
	}

	// 2b. Directory at external .mcc path -> error.
	writeRawMCARecord(t, rf, 5, 0, compressionZlib|compressionExternalFlag, nil)
	if err := os.Mkdir(ExternalChunkPath(dir, 5, 0), 0o755); err != nil {
		t.Fatalf("mkdir .mcc: %v", err)
	}
	if _, err := rf.ReadChunk(5, 0); err == nil {
		t.Fatalf("expected error when .mcc path is a directory")
	}

	// 3. Zip-bomb in external .mcc (both zlib and gzip) -> ErrChunkPayloadTooLarge.
	bomb := make([]byte, maxChunkDecompressedBytes+512*1024)
	zlBomb, err := zlibDeflate(bomb)
	if err != nil {
		t.Fatalf("zlibDeflate bomb: %v", err)
	}
	writeRawMCARecord(t, rf, 2, 0, compressionZlib|compressionExternalFlag, nil)
	if err := os.WriteFile(ExternalChunkPath(dir, 2, 0), zlBomb, 0o644); err != nil {
		t.Fatalf("write zlBomb .mcc: %v", err)
	}
	if _, err := rf.ReadChunk(2, 0); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("external zlib zip-bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}

	var gzBomb bytes.Buffer
	gw := gzip.NewWriter(&gzBomb)
	_, _ = gw.Write(bomb)
	_ = gw.Close()
	writeRawMCARecord(t, rf, 3, 0, compressionGzip|compressionExternalFlag, nil)
	if err := os.WriteFile(ExternalChunkPath(dir, 3, 0), gzBomb.Bytes(), 0o644); err != nil {
		t.Fatalf("write gzBomb .mcc: %v", err)
	}
	if _, err := rf.ReadChunk(3, 0); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("external gzip zip-bomb err = %v, want ErrChunkPayloadTooLarge", err)
	}

	// 4. Oversized external uncompressed .mcc (> maxExternalCompressedBytes) -> ErrChunkPayloadTooLarge.
	writeRawMCARecord(t, rf, 4, 0, compressionNone|compressionExternalFlag, nil)
	oversizedMCC := ExternalChunkPath(dir, 4, 0)
	f, err := os.Create(oversizedMCC)
	if err != nil {
		t.Fatalf("create oversized .mcc: %v", err)
	}
	if err := f.Truncate(int64(maxExternalCompressedBytes) + 4096); err != nil {
		f.Close()
		t.Fatalf("truncate oversized .mcc: %v", err)
	}
	f.Close()
	if _, err := rf.ReadChunk(4, 0); !errors.Is(err, ErrChunkPayloadTooLarge) {
		t.Fatalf("oversized .mcc err = %v, want ErrChunkPayloadTooLarge", err)
	}

	// 5. Crash during .mca -> .mcc write (before rename): old inline chunk stays intact and no temp file left.
	orig := []byte("original-inline-chunk-safe")
	if err := rf.WriteChunk(6, 0, orig); err != nil {
		t.Fatalf("WriteChunk(6,0) orig: %v", err)
	}
	errInjected := errors.New("injected crash before .mcc rename")
	rf.mu.Lock()
	rf.onExternalWrite = func(string) error { return errInjected }
	rf.mu.Unlock()

	big := makeIncompressiblePayload(707, 1080*1024)
	if err := rf.WriteChunk(6, 0, big); !errors.Is(err, errInjected) {
		t.Fatalf("WriteChunk oversized with crash err = %v, want %v", err, errInjected)
	}
	rf.mu.Lock()
	rf.onExternalWrite = nil
	rf.mu.Unlock()

	gotOrig, err := rf.ReadChunk(6, 0)
	if err != nil || !bytes.Equal(gotOrig, orig) {
		t.Fatalf("original chunk corrupted after failed .mcc upgrade: err=%v got=%q", err, gotOrig)
	}
	if _, err := os.Stat(ExternalChunkPath(dir, 6, 0)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed .mcc upgrade left .mcc file behind: %v", err)
	}
	assertNoMCCTempFiles(t, dir)

	// 6. Crash on 2nd .mca fsync during .mcc -> .mca downgrade: stale .mcc MUST NOT be deleted yet.
	if err := rf.WriteChunk(7, 0, big); err != nil {
		t.Fatalf("WriteChunk(7,0) big: %v", err)
	}
	mcc7 := ExternalChunkPath(dir, 7, 0)
	var syncCalls int
	errSync2 := errors.New("injected 2nd fsync failure")
	rf.mu.Lock()
	rf.onSync = func() error {
		syncCalls++
		if syncCalls == 2 {
			return errSync2
		}
		return nil
	}
	rf.mu.Unlock()

	if err := rf.WriteChunk(7, 0, orig); !errors.Is(err, errSync2) {
		t.Fatalf("downgrade with 2nd fsync fail err = %v, want %v", err, errSync2)
	}
	rf.mu.Lock()
	rf.onSync = nil
	rf.mu.Unlock()
	if _, err := os.Stat(mcc7); err != nil {
		t.Fatalf("old .mcc was prematurely deleted despite 2nd fsync failure: %v", err)
	}
}
