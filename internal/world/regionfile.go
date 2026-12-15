package world

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// regionfile.go implements the Anvil .mca (RegionFile) container format: an
// 8192-byte header (1024-entry offset table + 1024-entry timestamp table)
// followed by 4096-byte-aligned chunk data records. Each record is a 4-byte
// big-endian length, a 1-byte compression type (2 = zlib), and the compressed
// NBT payload. This is the on-disk transport only; chunk NBT encoding lives in
// store.go.
//
// A region covers 32×32 chunks. The offset table index for a chunk is
// (localZ<<5)|localX, with localX/localZ in 0..31. Offset value 0 means the
// chunk is absent.

const (
	sectorSize      = 4096
	headerSectors   = 2 // offset table + timestamp table = 8192 bytes
	chunksPerRegion = 32 * 32
	compressionZlib = 2
)

// zeroSector supplies the zero padding that rounds a record up to a sector.
var zeroSector [sectorSize]byte

// zeroHeader supplies the initial zeroed 8 KiB header for new region files.
var zeroHeader [headerSectors * sectorSize]byte

// ErrChunkNotFound is returned when a chunk's offset is 0 (not stored) or the
// region file does not exist.
var ErrChunkNotFound = errors.New("world: chunk not found in region")

// RegionFile is an open Anvil .mca file. It is safe for concurrent use:
// ReadAt/WriteAt do not mutate the file offset, so an RWMutex lets concurrent
// readers read and decompress in parallel while writes and Close stay exclusive.
type RegionFile struct {
	path           string
	f              *os.File
	mu             sync.RWMutex
	offsets        [chunksPerRegion]uint32 // packed: bits 0-7 sector count, 8-31 sector offset
	timestamps     [chunksPerRegion]uint32 // Unix epoch seconds per chunk slot
	sectorRefs     []uint16                // reference count per 4KiB sector; 0 = free
	syncWrites     bool                    // when true, fsync payloads and header per write/batch
	dirty          bool                    // true if writes occurred since last durable Sync
	pendingRelease []uint32                // old sector locations pinned until next durable Sync
	closed         bool

	// Optional hooks used by tests to count or inject failures on fsync / clock.
	onSync  func() error
	nowUnix func() uint32
}

// RegionChunkWrite describes one chunk payload in a batched region write.
type RegionChunkWrite struct {
	LocalX int
	LocalZ int
	NBT    []byte
}

// OpenRegion opens (creating if needed) r.<regionX>.<regionZ>.mca under dir.
// The 8192-byte header is read; a new file is initialized with a zeroed header.
func OpenRegion(dir string, regionX, regionZ int) (*RegionFile, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("r.%d.%d.mca", regionX, regionZ))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	rf := &RegionFile{
		path:       path,
		f:          f,
		syncWrites: true,
	}

	// Initialize or load the header.
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	totalSectors := headerSectors
	if info.Size() < headerSectors*sectorSize {
		// New/short file: write a zeroed header (two sectors).
		if _, err := f.WriteAt(zeroHeader[:], 0); err != nil {
			f.Close()
			return nil, err
		}
	} else {
		var hdr [headerSectors * sectorSize]byte
		if _, err := f.ReadAt(hdr[:], 0); err != nil {
			f.Close()
			return nil, err
		}
		for i := 0; i < chunksPerRegion; i++ {
			rf.offsets[i] = binary.BigEndian.Uint32(hdr[i*4:])
			rf.timestamps[i] = binary.BigEndian.Uint32(hdr[sectorSize+i*4:])
		}
		if sectors := int((info.Size() + sectorSize - 1) / sectorSize); sectors > totalSectors {
			totalSectors = sectors
		}
	}
	rf.initSectorRefsLocked(totalSectors)
	return rf, nil
}

// SetSyncWrites controls whether chunk writes fsync synchronously (true by
// default). When false, old sector locations remain pinned in sectorRefs until
// Sync or Close completes so copy-on-write crash safety is preserved.
func (r *RegionFile) SetSyncWrites(enabled bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.syncWrites = enabled
	r.mu.Unlock()
}

// SyncWrites reports whether synchronous fsync is enabled on this RegionFile.
func (r *RegionFile) SyncWrites() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	v := r.syncWrites
	r.mu.RUnlock()
	return v
}

// Timestamp returns the last-modified Unix timestamp (seconds) recorded in the
// region header for local chunk (localX, localZ), or 0 if unset/out of bounds.
func (r *RegionFile) Timestamp(localX, localZ int) uint32 {
	if r == nil || localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return 0
	}
	r.mu.RLock()
	ts := r.timestamps[locationIndex(localX, localZ)]
	r.mu.RUnlock()
	return ts
}

// Sync flushes any buffered writes to disk and releases old copy-on-write
// sector allocations that were awaiting a durable fsync.
func (r *RegionFile) Sync() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.f == nil {
		return nil
	}
	if !r.dirty && len(r.pendingRelease) == 0 {
		return nil
	}
	if err := r.syncFileLocked(); err != nil {
		return err
	}
	for _, oldLoc := range r.pendingRelease {
		r.releaseLocationLocked(oldLoc)
	}
	r.pendingRelease = r.pendingRelease[:0]
	r.dirty = false
	return nil
}

func (r *RegionFile) syncFileLocked() error {
	if r.onSync != nil {
		if err := r.onSync(); err != nil {
			return err
		}
	}
	return r.f.Sync()
}

func (r *RegionFile) currentUnixTimestampLocked() uint32 {
	if r.nowUnix != nil {
		return r.nowUnix()
	}
	now := time.Now().Unix()
	if now < 0 {
		return 0
	}
	return uint32(now)
}

// locationIndex maps a chunk's in-region coords to its offset-table slot.
func locationIndex(localX, localZ int) int { return (localZ << 5) | localX }

// ReadChunk returns the decompressed NBT payload for the chunk, or
// ErrChunkNotFound when the chunk is absent.
func (r *RegionFile) ReadChunk(localX, localZ int) ([]byte, error) {
	if localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return nil, fmt.Errorf("world: local coordinates out of bounds")
	}

	// Only the file read needs the read lock; inflating the payload does not
	// touch the region, so concurrent readers read and decompress in parallel.
	record := acquireCodecBuf()
	defer releaseCodecBuf(record)
	payloadLen, err := r.readRecord(localX, localZ, record)
	if err != nil {
		return nil, err
	}
	raw := record.Bytes()[4 : 4+payloadLen]
	if raw[0] != compressionZlib {
		return nil, fmt.Errorf("world: unsupported compression type %d", raw[0])
	}
	return zlibInflate(raw[1:])
}

// readChunkInto reads and inflates the chunk's NBT payload directly into dst
// (which must be empty), avoiding the bytes.Clone copy ReadChunk makes for
// external callers.
func (r *RegionFile) readChunkInto(localX, localZ int, dst *bytes.Buffer) error {
	if localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return fmt.Errorf("world: local coordinates out of bounds")
	}
	record := acquireCodecBuf()
	defer releaseCodecBuf(record)
	payloadLen, err := r.readRecord(localX, localZ, record)
	if err != nil {
		return err
	}
	raw := record.Bytes()[4 : 4+payloadLen]
	if raw[0] != compressionZlib {
		return fmt.Errorf("world: unsupported compression type %d", raw[0])
	}
	return zlibInflateInto(dst, raw[1:])
}

// zlibInflateInto decompresses a zlib stream directly into dst using the shared
// zlibReaderPool from compress.go. On error the reader is dropped rather than
// returned to the pool.
func zlibInflateInto(dst *bytes.Buffer, src []byte) error {
	p, _ := zlibReaderPool.Get().(*pooledZlibReader)
	if p == nil {
		p = &pooledZlibReader{}
		p.br.Reset(src)
		zr, err := zlib.NewReader(&p.br)
		if err != nil {
			return err
		}
		p.zr = zr
	} else {
		p.br.Reset(src)
		if err := p.zr.(zlib.Resetter).Reset(&p.br, nil); err != nil {
			return err
		}
	}

	// Pre-size dst for typical NBT expansion without exceeding the pool cap.
	wantCap := len(src) * 6
	if wantCap < 64*1024 {
		wantCap = 64 * 1024
	}
	if wantCap > maxPooledCodecBufCap {
		wantCap = maxPooledCodecBufCap
	}
	dst.Grow(wantCap)
	lr := io.LimitReader(p.zr, maxChunkDecompressedBytes+1)
	n, err := dst.ReadFrom(lr)
	if err != nil {
		_ = p.zr.Close()
		return err
	}
	if n > maxChunkDecompressedBytes {
		_ = p.zr.Close()
		return ErrChunkPayloadTooLarge
	}
	if err := p.zr.Close(); err != nil {
		return err
	}
	p.br.Reset(nil)
	zlibReaderPool.Put(p)
	return nil
}

// readRecord reads the on-disk record (4-byte length prefix + compression byte
// + compressed payload) of a stored chunk into dst, which must be empty, in a
// single ReadAt syscall. It returns the payload length (compression byte +
// compressed data) or ErrChunkNotFound for an absent chunk.
func (r *RegionFile) readRecord(localX, localZ int, dst *bytes.Buffer) (int, error) {
	r.mu.RLock()
	loc := r.offsets[locationIndex(localX, localZ)]
	if loc == 0 {
		r.mu.RUnlock()
		return 0, ErrChunkNotFound
	}
	sectorOffset := int(loc >> 8)
	sectorCount := int(loc & 0xFF)
	if sectorOffset < headerSectors || sectorCount == 0 {
		r.mu.RUnlock()
		return 0, fmt.Errorf("world: invalid sector offset %d", sectorOffset)
	}

	readSize := sectorCount * sectorSize
	dst.Grow(readSize)
	buf := dst.AvailableBuffer()[:readSize]
	n, err := r.f.ReadAt(buf, int64(sectorOffset)*sectorSize)
	r.mu.RUnlock()

	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if n < 4 {
		if err != nil {
			return 0, err
		}
		return 0, io.ErrUnexpectedEOF
	}
	length := int(binary.BigEndian.Uint32(buf[:4]))
	// length covers compression-type byte + compressed payload, and must fit
	// within the allocated sectors (minus the 4 length bytes).
	maxLen := readSize - 4
	if length <= 0 || length > maxLen {
		return 0, fmt.Errorf("world: chunk length %d out of range (max %d)", length, maxLen)
	}
	if n < 4+length {
		if err != nil {
			return 0, err
		}
		return 0, io.ErrUnexpectedEOF
	}
	dst.Write(buf[:4+length])
	return length, nil
}

// WriteChunk stores the NBT payload for the chunk, allocating (or reusing)
// sectors and updating the offset + timestamp tables.
func (r *RegionFile) WriteChunk(localX, localZ int, nbt []byte) error {
	var single [1]RegionChunkWrite
	single[0] = RegionChunkWrite{LocalX: localX, LocalZ: localZ, NBT: nbt}
	return r.WriteChunksBatch(single[:])
}

// WriteChunksBatch atomically stores multiple chunk payloads into this region
// using copy-on-write sector allocation. When syncWrites is true, it performs
// at most 2 fsync calls for the entire batch (one after all payloads are
// written, one after the offset+timestamp header is written) before releasing
// previous sectors. When syncWrites is false, old sectors stay pinned in
// sectorRefs until the next durable Sync or Close.
func (r *RegionFile) WriteChunksBatch(items []RegionChunkWrite) error {
	if len(items) == 0 {
		return nil
	}

	// Deduplicate repeated chunk slots within a single batch (last write wins)
	// while validating coordinates and compressing outside r.mu.
	type preparedWrite struct {
		idx           int
		rec           *bytes.Buffer
		sectorsNeeded int
	}

	dedup := items
	if len(items) > 1 {
		lastPos := make(map[int]int, len(items))
		for i, it := range items {
			if it.LocalX < 0 || it.LocalX > 31 || it.LocalZ < 0 || it.LocalZ > 31 {
				return fmt.Errorf("world: local coordinates out of bounds")
			}
			lastPos[locationIndex(it.LocalX, it.LocalZ)] = i
		}
		if len(lastPos) < len(items) {
			filtered := make([]RegionChunkWrite, 0, len(lastPos))
			for i, it := range items {
				if lastPos[locationIndex(it.LocalX, it.LocalZ)] == i {
					filtered = append(filtered, it)
				}
			}
			dedup = filtered
		}
	} else {
		if items[0].LocalX < 0 || items[0].LocalX > 31 || items[0].LocalZ < 0 || items[0].LocalZ > 31 {
			return fmt.Errorf("world: local coordinates out of bounds")
		}
	}

	var stackPrepared [1]preparedWrite
	var prepared []preparedWrite
	if len(dedup) == 1 {
		prepared = stackPrepared[:0]
	} else {
		prepared = make([]preparedWrite, 0, len(dedup))
	}
	defer func() {
		for _, p := range prepared {
			releaseCodecBuf(p.rec)
		}
	}()

	for _, it := range dedup {
		rec := acquireCodecBuf()
		var hdr [5]byte
		hdr[4] = compressionZlib
		rec.Write(hdr[:])
		if err := zlibDeflateInto(rec, it.NBT); err != nil {
			releaseCodecBuf(rec)
			return err
		}
		totalLen := rec.Len()
		sectorsNeeded := (totalLen + sectorSize - 1) / sectorSize
		if sectorsNeeded > 255 {
			releaseCodecBuf(rec)
			return fmt.Errorf("world: chunk too large: %d bytes (%d sectors)", totalLen, sectorsNeeded)
		}
		binary.BigEndian.PutUint32(rec.Bytes(), uint32(totalLen-4))
		rec.Write(zeroSector[:sectorsNeeded*sectorSize-totalLen])
		prepared = append(prepared, preparedWrite{
			idx:           locationIndex(it.LocalX, it.LocalZ),
			rec:           rec,
			sectorsNeeded: sectorsNeeded,
		})
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.f == nil {
		return os.ErrClosed
	}

	if len(r.sectorRefs) < headerSectors {
		r.initSectorRefsLocked(r.endSectorLocked())
	}

	type plannedSlot struct {
		idx    int
		oldLoc uint32
		newLoc uint32
	}
	var stackPlanned [1]plannedSlot
	var planned []plannedSlot
	if len(prepared) == 1 {
		planned = stackPlanned[:0]
	} else {
		planned = make([]plannedSlot, 0, len(prepared))
	}

	// Copy-on-write over already-unreferenced sectors: oldLoc's sectors (and
	// any pendingRelease sectors from earlier unsynced writes) stay referenced
	// until the new header is durably synced.
	rollbackAllocated := func() {
		for _, pl := range planned {
			r.releaseLocationLocked(pl.newLoc)
		}
	}

	for _, p := range prepared {
		offset := r.findFreeSectorsLocked(p.sectorsNeeded)
		if offset > 0xFFFFFF {
			rollbackAllocated()
			return fmt.Errorf("world: region file offset overflow: %d", offset)
		}
		newLoc := uint32(offset<<8) | uint32(p.sectorsNeeded)
		if _, err := r.f.WriteAt(p.rec.Bytes(), int64(offset)*sectorSize); err != nil {
			rollbackAllocated()
			return err
		}
		// Mark used immediately so subsequent items in this batch never overlap.
		r.markSectorsUsedLocked(offset, p.sectorsNeeded)
		planned = append(planned, plannedSlot{
			idx:    p.idx,
			oldLoc: r.offsets[p.idx],
			newLoc: newLoc,
		})
	}

	// Publish new header locations only after all complete records are durable.
	if r.syncWrites {
		if err := r.syncFileLocked(); err != nil {
			rollbackAllocated()
			return err
		}
	}

	ts := r.currentUnixTimestampLocked()
	if len(planned) == 1 {
		pl := planned[0]
		var locBytes [4]byte
		binary.BigEndian.PutUint32(locBytes[:], pl.newLoc)
		if _, err := r.f.WriteAt(locBytes[:], int64(pl.idx*4)); err != nil {
			// Keep new sectors referenced: the header write may have partially landed.
			return err
		}
		var tsBytes [4]byte
		binary.BigEndian.PutUint32(tsBytes[:], ts)
		if _, err := r.f.WriteAt(tsBytes[:], int64(sectorSize+pl.idx*4)); err != nil {
			return err
		}
	} else {
		var hdr [headerSectors * sectorSize]byte
		for i, loc := range r.offsets {
			binary.BigEndian.PutUint32(hdr[i*4:], loc)
		}
		for i, t := range r.timestamps {
			binary.BigEndian.PutUint32(hdr[sectorSize+i*4:], t)
		}
		for _, pl := range planned {
			binary.BigEndian.PutUint32(hdr[pl.idx*4:], pl.newLoc)
			binary.BigEndian.PutUint32(hdr[sectorSize+pl.idx*4:], ts)
		}
		if _, err := r.f.WriteAt(hdr[:], 0); err != nil {
			// Keep new sectors referenced: the header write may have partially landed.
			return err
		}
	}

	if r.syncWrites {
		if err := r.syncFileLocked(); err != nil {
			// Header write landed on OS cache but Sync failed; keep both old
			// and new sectors referenced so neither can be overwritten.
			return err
		}
		for _, pl := range planned {
			r.offsets[pl.idx] = pl.newLoc
			r.timestamps[pl.idx] = ts
			r.releaseLocationLocked(pl.oldLoc)
		}
		for _, oldLoc := range r.pendingRelease {
			r.releaseLocationLocked(oldLoc)
		}
		r.pendingRelease = r.pendingRelease[:0]
		r.dirty = false
		return nil
	}

	// Deferred sync mode (SyncChunkWrites=false): commit in-memory header view,
	// but keep oldLoc sectors pinned in pendingRelease until Sync or Close.
	for _, pl := range planned {
		r.offsets[pl.idx] = pl.newLoc
		r.timestamps[pl.idx] = ts
		if pl.oldLoc != 0 {
			r.pendingRelease = append(r.pendingRelease, pl.oldLoc)
		}
	}
	r.dirty = true
	return nil
}

// initSectorRefsLocked builds the per-sector reference count table from the
// 1024 header offset entries and totalSectors file length. Caller holds r.mu.
func (r *RegionFile) initSectorRefsLocked(totalSectors int) {
	if totalSectors < headerSectors {
		totalSectors = headerSectors
	}
	maxSector := totalSectors
	maxReasonable := totalSectors + 256
	for _, loc := range r.offsets {
		if loc == 0 {
			continue
		}
		off := int(loc >> 8)
		cnt := int(loc & 0xFF)
		if off < headerSectors || cnt == 0 {
			continue
		}
		end := off + cnt
		if end > maxSector && end <= maxReasonable {
			maxSector = end
		}
	}
	r.sectorRefs = make([]uint16, maxSector)
	for s := 0; s < headerSectors; s++ {
		r.sectorRefs[s] = 1
	}
	for _, loc := range r.offsets {
		if loc == 0 {
			continue
		}
		off := int(loc >> 8)
		cnt := int(loc & 0xFF)
		if off < headerSectors || cnt == 0 {
			continue
		}
		end := off + cnt
		if end > len(r.sectorRefs) {
			continue
		}
		for s := off; s < end; s++ {
			r.sectorRefs[s]++
		}
	}
}

// findFreeSectorsLocked returns the lowest sector offset >= headerSectors where
// sectorsNeeded contiguous unreferenced sectors can be written. If free sectors
// exist at the end of the file, allocation starts there and extends only by the
// remaining deficit. Caller holds r.mu.
func (r *RegionFile) findFreeSectorsLocked(sectorsNeeded int) int {
	runStart := -1
	runLen := 0
	for s := headerSectors; s < len(r.sectorRefs); s++ {
		if r.sectorRefs[s] == 0 {
			if runStart < 0 {
				runStart = s
			}
			runLen++
			if runLen >= sectorsNeeded {
				return runStart
			}
		} else {
			runStart = -1
			runLen = 0
		}
	}
	if runStart >= 0 {
		return runStart
	}
	if len(r.sectorRefs) < headerSectors {
		return headerSectors
	}
	return len(r.sectorRefs)
}

func (r *RegionFile) markSectorsUsedLocked(offset, count int) {
	end := offset + count
	if end > len(r.sectorRefs) {
		grown := make([]uint16, end)
		copy(grown, r.sectorRefs)
		r.sectorRefs = grown
	}
	for s := offset; s < end; s++ {
		r.sectorRefs[s]++
	}
}

func (r *RegionFile) releaseLocationLocked(loc uint32) {
	if loc == 0 {
		return
	}
	off := int(loc >> 8)
	cnt := int(loc & 0xFF)
	if off < headerSectors || cnt == 0 {
		return
	}
	end := off + cnt
	if end > len(r.sectorRefs) {
		end = len(r.sectorRefs)
	}
	for s := off; s < end; s++ {
		if r.sectorRefs[s] > 0 {
			r.sectorRefs[s]--
		}
	}
}

// writeTablesLocked writes the offset + timestamp tables back to the header.
// Caller holds r.mu.
func (r *RegionFile) writeTablesLocked() error {
	var hdr [headerSectors * sectorSize]byte
	for i, loc := range r.offsets {
		binary.BigEndian.PutUint32(hdr[i*4:], loc)
	}
	for i, ts := range r.timestamps {
		binary.BigEndian.PutUint32(hdr[sectorSize+i*4:], ts)
	}
	if _, err := r.f.WriteAt(hdr[:], 0); err != nil {
		return err
	}
	return nil
}

// endSectorLocked returns the sector index just past the highest used sector,
// i.e. where new chunk data can be appended. Caller holds r.mu.
func (r *RegionFile) endSectorLocked() int {
	maxUsed := headerSectors
	if info, err := r.f.Stat(); err == nil {
		if sectors := int((info.Size() + sectorSize - 1) / sectorSize); sectors > maxUsed {
			maxUsed = sectors
		}
	}
	for _, loc := range r.offsets {
		if loc == 0 {
			continue
		}
		end := int(loc>>8) + int(loc&0xFF)
		if end > maxUsed {
			maxUsed = end
		}
	}
	return maxUsed
}

// Close flushes any pending unsynced writes and releases the underlying file handle.
func (r *RegionFile) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	var firstErr error
	if r.f != nil && (r.dirty || len(r.pendingRelease) > 0) {
		if err := r.syncFileLocked(); err != nil {
			firstErr = err
		} else {
			for _, oldLoc := range r.pendingRelease {
				r.releaseLocationLocked(oldLoc)
			}
			r.pendingRelease = r.pendingRelease[:0]
			r.dirty = false
		}
	}
	r.closed = true
	if r.f != nil {
		if err := r.f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// regionIndex computes world-chunk → (region, local) coordinates with proper
// floor division for negative chunk coordinates.
func regionIndex(cx, cz int32) (regionX, regionZ, localX, localZ int) {
	// Arithmetic shift floors toward negative infinity for negative values.
	regionX = int(cx >> 5)
	regionZ = int(cz >> 5)
	localX = int(cx) - regionX*32
	localZ = int(cz) - regionZ*32
	return
}

// ensure io.EOF is referenced to keep the import honest when ReadAt paths vary.
var _ = io.EOF

// (zlib helpers live in compress.go to keep this file format-focused; the
// references below are satisfied there.)
var _ = bytes.Equal
