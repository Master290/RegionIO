package anvil

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// regionfile.go implements the Anvil .mca (RegionFile) container format: an
// 8192-byte header (1024-entry offset table + 1024-entry timestamp table)
// followed by 4096-byte-aligned chunk data records. Each record is a 4-byte
// big-endian length, a 1-byte compression type (1 = gzip, 2 = zlib,
// 3 = uncompressed; bit 0x80 = external c.<cx>.<cz>.mcc file), and the
// compressed NBT payload (inline when bit 0x80 is clear). This is the on-disk
// transport only; chunk NBT encoding lives in store.go.
//
// A region covers 32×32 chunks. The offset table index for a chunk is
// (localZ<<5)|localX, with localX/localZ in 0..31. Offset value 0 means the
// chunk is absent.

const (
	SectorSize              = 4096
	HeaderSectors           = 2 // offset table + timestamp table = 8192 bytes
	ChunksPerRegion         = 32 * 32
	MaxInlineSectors        = 255 // 255 * 4096 = 1,044,480 bytes (1 MiB - 4 KiB)
	CompressionGzip         = 1
	CompressionZlib         = 2
	CompressionNone         = 3
	CompressionExternalFlag = 0x80

	sectorSize              = SectorSize
	headerSectors           = HeaderSectors
	chunksPerRegion         = ChunksPerRegion
	maxInlineSectors        = MaxInlineSectors
	compressionGzip         = CompressionGzip
	compressionZlib         = CompressionZlib
	compressionNone         = CompressionNone
	compressionExternalFlag = CompressionExternalFlag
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
	dir              string
	regionX          int
	regionZ          int
	path             string
	f                *os.File
	mu               sync.RWMutex
	offsets          [chunksPerRegion]uint32 // packed: bits 0-7 sector count, 8-31 sector offset
	timestamps       [chunksPerRegion]uint32 // Unix epoch seconds per chunk slot
	external         [chunksPerRegion]bool   // tracks slots known to use external c.<cx>.<cz>.mcc
	sectorRefs       []uint16                // reference count per 4KiB sector; 0 = free
	syncWrites       bool                    // when true, fsync payloads and header per write/batch
	dirty            bool                    // true if writes occurred since last durable Sync
	dirDirty         bool                    // true if .mcc files were created/removed without dir sync
	pendingRelease   []uint32                // old sector locations pinned until next durable Sync
	pendingSyncMCC   map[string]struct{}     // external .mcc paths awaiting fsync (SyncChunkWrites=false)
	pendingDeleteMCC map[string]struct{}     // stale .mcc paths awaiting deletion after durable .mca Sync
	closed           bool

	// Optional hooks used by tests to count or inject failures on fsync / clock / .mcc writes.
	onSync          func() error
	onDirSync       func(dir string) error
	onExternalWrite func(path string) error
	nowUnix         func() uint32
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
	cleanDir := filepath.Clean(dir)
	path := filepath.Join(cleanDir, fmt.Sprintf("r.%d.%d.mca", regionX, regionZ))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	rf := &RegionFile{
		dir:        cleanDir,
		regionX:    regionX,
		regionZ:    regionZ,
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

// Location returns the packed Anvil header offset-table entry
// ((sectorOffset<<8)|sectorCount) for local chunk (localX, localZ), or 0 if
// unset/out of bounds.
func (r *RegionFile) Location(localX, localZ int) uint32 {
	if r == nil || localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return 0
	}
	r.mu.RLock()
	loc := r.offsets[locationIndex(localX, localZ)]
	r.mu.RUnlock()
	return loc
}

// OffsetsSnapshot returns a concurrency-safe copy of the 1024-entry Anvil
// offset table for this open region file.
func (r *RegionFile) OffsetsSnapshot() [ChunksPerRegion]uint32 {
	var out [ChunksPerRegion]uint32
	if r == nil {
		return out
	}
	r.mu.RLock()
	out = r.offsets
	r.mu.RUnlock()
	return out
}

// Path returns the filesystem path of the open .mca region file.
func (r *RegionFile) Path() string {
	if r == nil {
		return ""
	}
	return r.path
}

// SetSyncHook overrides the fsync implementation (used by tests to count or
// inject fsync errors). Pass nil to restore standard file syncing.
func (r *RegionFile) SetSyncHook(fn func() error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.onSync = fn
	r.mu.Unlock()
}

// SetClockHook overrides the Unix timestamp source used when updating chunk
// header timestamps. Pass nil to restore time.Now().
func (r *RegionFile) SetClockHook(fn func() uint32) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.nowUnix = fn
	r.mu.Unlock()
}

// Sync flushes any buffered writes to disk, syncs deferred external .mcc files
// before syncing the .mca header, releases old copy-on-write sector
// allocations, and removes stale .mcc files once the .mca header is durable.
func (r *RegionFile) Sync() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.f == nil {
		return nil
	}
	return r.syncPendingLocked()
}

func (r *RegionFile) syncPendingLocked() error {
	if !r.dirty && !r.dirDirty && len(r.pendingRelease) == 0 && len(r.pendingSyncMCC) == 0 && len(r.pendingDeleteMCC) == 0 {
		return nil
	}
	// 1. Flush any deferred external .mcc files before syncing the .mca header
	//    that references them.
	if len(r.pendingSyncMCC) > 0 {
		for mccPath := range r.pendingSyncMCC {
			if err := syncExistingFile(mccPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := r.syncDirLocked(); err != nil {
			return err
		}
		clear(r.pendingSyncMCC)
		r.dirDirty = false
	} else if r.dirDirty {
		if err := r.syncDirLocked(); err != nil {
			return err
		}
		r.dirDirty = false
	}

	// 2. Sync the .mca container so all headers and inline records are durable.
	if r.dirty || len(r.pendingRelease) > 0 || len(r.pendingDeleteMCC) > 0 {
		if err := r.syncFileLocked(); err != nil {
			return err
		}
	}

	// 3. Release old CoW sector allocations now that the new header is durable.
	for _, oldLoc := range r.pendingRelease {
		r.releaseLocationLocked(oldLoc)
	}
	r.pendingRelease = r.pendingRelease[:0]
	r.dirty = false

	// 4. Remove stale .mcc files only after the new .mca header is durable.
	if len(r.pendingDeleteMCC) > 0 {
		removedAny := false
		for mccPath := range r.pendingDeleteMCC {
			if err := os.Remove(mccPath); err == nil {
				removedAny = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			delete(r.pendingDeleteMCC, mccPath)
		}
		if removedAny {
			if err := r.syncDirLocked(); err != nil {
				return err
			}
		}
	}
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

func (r *RegionFile) syncDirLocked() error {
	if r.onDirSync != nil {
		if err := r.onDirSync(r.dir); err != nil {
			return err
		}
	}
	if r.dir == "" || runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(r.dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func syncExistingFile(path string) error {
	// Open O_RDWR (without O_CREATE/O_TRUNC): Windows FlushFileBuffers requires write access.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// ExternalChunkPath returns the canonical vanilla Anvil external chunk path
// (`c.<cx>.<cz>.mcc`) inside dir for world chunk coordinates (cx, cz).
func ExternalChunkPath(dir string, cx, cz int32) string {
	return filepath.Join(filepath.Clean(dir), fmt.Sprintf("c.%d.%d.mcc", cx, cz))
}

// externalChunkPath resolves and validates the external chunk path for local
// coordinates (localX, localZ) within this region, enforcing strict directory
// containment inside r.dir.
func (r *RegionFile) externalChunkPath(localX, localZ int) (string, error) {
	if localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return "", fmt.Errorf("world: local coordinates out of bounds")
	}
	if r.dir == "" {
		return "", fmt.Errorf("world: region directory is empty")
	}
	cx := r.regionX*32 + localX
	cz := r.regionZ*32 + localZ
	name := fmt.Sprintf("c.%d.%d.mcc", cx, cz)
	full := filepath.Clean(filepath.Join(r.dir, name))
	if filepath.Dir(full) != r.dir || filepath.Base(full) != name {
		return "", fmt.Errorf("world: invalid external chunk path for (%d,%d)", cx, cz)
	}
	return full, nil
}

// writeExternalFileLocked atomically writes payload to mccPath via a temporary
// file in r.dir, fsyncing the temp file and directory when syncNow is true.
func (r *RegionFile) writeExternalFileLocked(mccPath string, payload []byte, syncNow bool) error {
	tmp, err := os.CreateTemp(r.dir, ".c.*.mcc.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if syncNow {
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if r.onExternalWrite != nil {
		if err := r.onExternalWrite(mccPath); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpName, mccPath); err != nil {
		return err
	}
	cleanupTmp = false
	if syncNow {
		return r.syncDirLocked()
	}
	return nil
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
// ErrChunkNotFound when the chunk is absent. Supports Anvil codecs 1 (gzip),
// 2 (zlib), and 3 (uncompressed), as well as external c.<cx>.<cz>.mcc chunks
// marked with compression bit 0x80.
func (r *RegionFile) ReadChunk(localX, localZ int) ([]byte, error) {
	if localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return nil, fmt.Errorf("world: local coordinates out of bounds")
	}
	dst := acquireCodecBuf()
	defer releaseCodecBuf(dst)
	if err := r.readChunkInto(localX, localZ, dst); err != nil {
		return nil, err
	}
	return bytes.Clone(dst.Bytes()), nil
}

// ReadChunkInto reads and inflates the chunk's NBT payload directly into dst
// (which is reset before use), avoiding the final clone when the caller only
// needs the bytes until decoding finishes.
func (r *RegionFile) ReadChunkInto(localX, localZ int, dst *bytes.Buffer) error {
	return r.readChunkInto(localX, localZ, dst)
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
	payloadLen, extData, err := r.readRecordWithExternal(localX, localZ, record)
	if err != nil {
		return err
	}
	raw := record.Bytes()[4 : 4+payloadLen]
	compByte := raw[0]
	isExternal := (compByte & compressionExternalFlag) != 0
	codec := compByte &^ compressionExternalFlag
	if isExternal {
		return decodeChunkPayloadInto(dst, codec, compByte, extData)
	}
	return decodeChunkPayloadInto(dst, codec, compByte, raw[1:])
}

func decodeChunkPayloadInto(dst *bytes.Buffer, codec, rawCompByte byte, src []byte) error {
	switch codec {
	case compressionGzip:
		return gzipInflateInto(dst, src)
	case compressionZlib:
		return zlibInflateInto(dst, src)
	case compressionNone:
		if len(src) > maxChunkDecompressedBytes {
			return ErrChunkPayloadTooLarge
		}
		dst.Grow(len(src))
		_, err := dst.Write(src)
		return err
	default:
		return fmt.Errorf("world: unsupported compression type %d", rawCompByte)
	}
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

// readRecordWithExternal reads the on-disk record (4-byte length prefix +
// compression byte + inline payload) of a stored chunk into dst, which must be
// empty. When the compression byte sets compressionExternalFlag (0x80), it also
// reads the external c.<cx>.<cz>.mcc file while still holding r.mu.RLock so
// concurrent writers cannot rename or unlink the file mid-read (critical on
// Windows as well as POSIX).
func (r *RegionFile) readRecordWithExternal(localX, localZ int, dst *bytes.Buffer) (int, []byte, error) {
	r.mu.RLock()
	if r.closed || r.f == nil {
		r.mu.RUnlock()
		return 0, nil, os.ErrClosed
	}
	loc := r.offsets[locationIndex(localX, localZ)]
	if loc == 0 {
		r.mu.RUnlock()
		return 0, nil, ErrChunkNotFound
	}
	sectorOffset := int(loc >> 8)
	sectorCount := int(loc & 0xFF)
	if sectorOffset < headerSectors || sectorCount == 0 {
		r.mu.RUnlock()
		return 0, nil, fmt.Errorf("world: invalid sector offset %d", sectorOffset)
	}

	readSize := sectorCount * sectorSize
	dst.Grow(readSize)
	buf := dst.AvailableBuffer()[:readSize]
	n, err := r.f.ReadAt(buf, int64(sectorOffset)*sectorSize)
	if err != nil && !errors.Is(err, io.EOF) {
		r.mu.RUnlock()
		return 0, nil, err
	}
	if n < 4 {
		r.mu.RUnlock()
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, io.ErrUnexpectedEOF
	}
	length := int(binary.BigEndian.Uint32(buf[:4]))
	// length covers compression-type byte + compressed payload, and must fit
	// within the allocated sectors (minus the 4 length bytes).
	maxLen := readSize - 4
	if length <= 0 || length > maxLen {
		r.mu.RUnlock()
		return 0, nil, fmt.Errorf("world: chunk length %d out of range (max %d)", length, maxLen)
	}
	if n < 4+length {
		r.mu.RUnlock()
		if err != nil {
			return 0, nil, err
		}
		return 0, nil, io.ErrUnexpectedEOF
	}
	dst.Write(buf[:4+length])
	compByte := buf[4]

	var extData []byte
	if (compByte & compressionExternalFlag) != 0 {
		codec := compByte &^ compressionExternalFlag
		if codec != compressionGzip && codec != compressionZlib && codec != compressionNone {
			r.mu.RUnlock()
			return 0, nil, fmt.Errorf("world: unsupported compression type %d", compByte)
		}
		extData, err = r.readExternalFileLocked(localX, localZ)
		r.mu.RUnlock()
		if err != nil {
			return 0, nil, err
		}
		return length, extData, nil
	}
	r.mu.RUnlock()
	return length, nil, nil
}

// readExternalFileLocked reads c.<cx>.<cz>.mcc under r.mu.RLock, enforcing
// path validation, regular-file checks, and maxExternalCompressedBytes.
func (r *RegionFile) readExternalFileLocked(localX, localZ int) ([]byte, error) {
	mccPath, err := r.externalChunkPath(localX, localZ)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(mccPath)
	if err != nil {
		return nil, fmt.Errorf("world: open external chunk %s: %w", filepath.Base(mccPath), err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("world: external chunk path %s is a directory", filepath.Base(mccPath))
	}
	if info.Size() > maxExternalCompressedBytes {
		return nil, ErrChunkPayloadTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, maxExternalCompressedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxExternalCompressedBytes {
		return nil, ErrChunkPayloadTooLarge
	}
	return data, nil
}

// readRecord reads the on-disk record (4-byte length prefix + compression byte
// + compressed payload) of a stored chunk into dst, which must be empty.
func (r *RegionFile) readRecord(localX, localZ int, dst *bytes.Buffer) (int, error) {
	length, _, err := r.readRecordWithExternal(localX, localZ, dst)
	return length, err
}

// WriteChunk stores the NBT payload for the chunk, allocating (or reusing)
// sectors and updating the offset + timestamp tables. Payloads whose compressed
// record exceeds 255 sectors (1 MiB - 4 KiB) are written atomically to an
// external c.<cx>.<cz>.mcc file with a 1-sector external marker (comp = 2|0x80)
// stored in the .mca container.
func (r *RegionFile) WriteChunk(localX, localZ int, nbt []byte) error {
	var single [1]RegionChunkWrite
	single[0] = RegionChunkWrite{LocalX: localX, LocalZ: localZ, NBT: nbt}
	return r.WriteChunksBatch(single[:])
}

// DeleteChunk removes chunk (localX, localZ) from the .mca header, releases
// its sectors after fsync (or defers release/unlink until Sync/Close when
// syncWrites is false), and deletes any stale external c.<cx>.<cz>.mcc file.
func (r *RegionFile) DeleteChunk(localX, localZ int) error {
	if localX < 0 || localX > 31 || localZ < 0 || localZ > 31 {
		return fmt.Errorf("world: local coordinates out of bounds")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.f == nil {
		return os.ErrClosed
	}

	idx := locationIndex(localX, localZ)
	oldLoc := r.offsets[idx]
	maybeHadMCC := r.external[idx] || (oldLoc != 0 && (oldLoc&0xFF) == 1)
	if oldLoc == 0 && !maybeHadMCC {
		return nil
	}

	var zero4 [4]byte
	if _, err := r.f.WriteAt(zero4[:], int64(idx*4)); err != nil {
		return err
	}
	if _, err := r.f.WriteAt(zero4[:], int64(sectorSize+idx*4)); err != nil {
		return err
	}

	var mccPath string
	if maybeHadMCC {
		mccPath, _ = r.externalChunkPath(localX, localZ)
	}

	if r.syncWrites {
		if err := r.syncFileLocked(); err != nil {
			return err
		}
		r.offsets[idx] = 0
		r.timestamps[idx] = 0
		r.external[idx] = false
		r.releaseLocationLocked(oldLoc)
		if mccPath != "" {
			delete(r.pendingSyncMCC, mccPath)
			delete(r.pendingDeleteMCC, mccPath)
			if err := os.Remove(mccPath); err == nil {
				if err := r.syncDirLocked(); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}

	r.offsets[idx] = 0
	r.timestamps[idx] = 0
	r.external[idx] = false
	if oldLoc != 0 {
		r.pendingRelease = append(r.pendingRelease, oldLoc)
	}
	if mccPath != "" {
		delete(r.pendingSyncMCC, mccPath)
		if r.pendingDeleteMCC == nil {
			r.pendingDeleteMCC = make(map[string]struct{})
		}
		r.pendingDeleteMCC[mccPath] = struct{}{}
	}
	r.dirty = true
	return nil
}

// WriteChunksBatch atomically stores multiple chunk payloads into this region
// using copy-on-write sector allocation. Oversized chunks (>255 sectors) are
// atomically written to external c.<cx>.<cz>.mcc files with a 1-sector marker
// (comp = 2|0x80) inside .mca. When syncWrites is true, it performs at most 2
// fsync calls on the .mca file for the entire batch (one after all records are
// written, one after the offset+timestamp header is written) before releasing
// previous sectors and cleaning up stale .mcc files. When syncWrites is false,
// old sectors and stale .mcc removals stay deferred until the next durable
// Sync or Close.
func (r *RegionFile) WriteChunksBatch(items []RegionChunkWrite) error {
	if len(items) == 0 {
		return nil
	}

	// Deduplicate repeated chunk slots within a single batch (last write wins)
	// while validating coordinates and compressing outside r.mu.
	type preparedWrite struct {
		localX        int
		localZ        int
		idx           int
		rec           *bytes.Buffer // inline padded record, or 1-sector external marker
		extBuf        *bytes.Buffer // non-nil when oversized; payload is extBuf.Bytes()[5:extTotalLen]
		extTotalLen   int
		sectorsNeeded int
		isExternal    bool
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
			releaseCodecBuf(p.extBuf)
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
		if sectorsNeeded > maxInlineSectors {
			if totalLen-5 > maxExternalCompressedBytes {
				releaseCodecBuf(rec)
				return ErrChunkPayloadTooLarge
			}
			marker := acquireCodecBuf()
			var mHdr [5]byte
			binary.BigEndian.PutUint32(mHdr[:4], 1)
			mHdr[4] = compressionZlib | compressionExternalFlag
			marker.Write(mHdr[:])
			marker.Write(zeroSector[:sectorSize-5])
			prepared = append(prepared, preparedWrite{
				localX:        it.LocalX,
				localZ:        it.LocalZ,
				idx:           locationIndex(it.LocalX, it.LocalZ),
				rec:           marker,
				extBuf:        rec,
				extTotalLen:   totalLen,
				sectorsNeeded: 1,
				isExternal:    true,
			})
			continue
		}
		binary.BigEndian.PutUint32(rec.Bytes(), uint32(totalLen-4))
		rec.Write(zeroSector[:sectorsNeeded*sectorSize-totalLen])
		prepared = append(prepared, preparedWrite{
			localX:        it.LocalX,
			localZ:        it.LocalZ,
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

	// Step 1: Atomically write any external c.<cx>.<cz>.mcc payloads BEFORE
	// modifying .mca records or headers so a failure leaves .mca untouched.
	for _, p := range prepared {
		if !p.isExternal {
			continue
		}
		mccPath, err := r.externalChunkPath(p.localX, p.localZ)
		if err != nil {
			return err
		}
		if err := r.writeExternalFileLocked(mccPath, p.extBuf.Bytes()[5:p.extTotalLen], r.syncWrites); err != nil {
			return err
		}
		delete(r.pendingDeleteMCC, mccPath)
		if !r.syncWrites {
			if r.pendingSyncMCC == nil {
				r.pendingSyncMCC = make(map[string]struct{})
			}
			r.pendingSyncMCC[mccPath] = struct{}{}
			r.dirDirty = true
		}
	}

	type plannedSlot struct {
		localX     int
		localZ     int
		idx        int
		oldLoc     uint32
		newLoc     uint32
		isExternal bool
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
			localX:     p.localX,
			localZ:     p.localZ,
			idx:        p.idx,
			oldLoc:     r.offsets[p.idx],
			newLoc:     newLoc,
			isExternal: p.isExternal,
		})
	}

	// Publish new header locations only after all complete records are durable.
	if r.syncWrites {
		// Also ensure any earlier deferred .mcc files are durable before syncing .mca.
		if len(r.pendingSyncMCC) > 0 {
			for mccPath := range r.pendingSyncMCC {
				if err := syncExistingFile(mccPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					rollbackAllocated()
					return err
				}
			}
			if err := r.syncDirLocked(); err != nil {
				rollbackAllocated()
				return err
			}
			clear(r.pendingSyncMCC)
			r.dirDirty = false
		}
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
			// and new sectors (and any old .mcc) intact so neither is lost.
			return err
		}
		var staleMCC []string
		for _, pl := range planned {
			maybeHadMCC := !pl.isExternal && pl.oldLoc != 0 && (r.external[pl.idx] || (pl.oldLoc&0xFF) == 1)
			r.offsets[pl.idx] = pl.newLoc
			r.timestamps[pl.idx] = ts
			r.external[pl.idx] = pl.isExternal
			r.releaseLocationLocked(pl.oldLoc)
			if maybeHadMCC {
				if mccPath, err := r.externalChunkPath(pl.localX, pl.localZ); err == nil {
					staleMCC = append(staleMCC, mccPath)
				}
			}
		}
		for _, oldLoc := range r.pendingRelease {
			r.releaseLocationLocked(oldLoc)
		}
		r.pendingRelease = r.pendingRelease[:0]
		r.dirty = false

		removedAny := false
		for _, mccPath := range staleMCC {
			delete(r.pendingDeleteMCC, mccPath)
			delete(r.pendingSyncMCC, mccPath)
			if err := os.Remove(mccPath); err == nil {
				removedAny = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		for mccPath := range r.pendingDeleteMCC {
			if err := os.Remove(mccPath); err == nil {
				removedAny = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			delete(r.pendingDeleteMCC, mccPath)
		}
		if removedAny || r.dirDirty {
			if err := r.syncDirLocked(); err != nil {
				return err
			}
			r.dirDirty = false
		}
		return nil
	}

	// Deferred sync mode (SyncChunkWrites=false): commit in-memory header view,
	// keep oldLoc sectors pinned in pendingRelease and defer stale .mcc removal
	// until Sync or Close durably flushes .mca.
	for _, pl := range planned {
		maybeHadMCC := !pl.isExternal && pl.oldLoc != 0 && (r.external[pl.idx] || (pl.oldLoc&0xFF) == 1)
		r.offsets[pl.idx] = pl.newLoc
		r.timestamps[pl.idx] = ts
		r.external[pl.idx] = pl.isExternal
		if pl.oldLoc != 0 {
			r.pendingRelease = append(r.pendingRelease, pl.oldLoc)
		}
		if maybeHadMCC {
			if mccPath, err := r.externalChunkPath(pl.localX, pl.localZ); err == nil {
				delete(r.pendingSyncMCC, mccPath)
				if r.pendingDeleteMCC == nil {
					r.pendingDeleteMCC = make(map[string]struct{})
				}
				r.pendingDeleteMCC[mccPath] = struct{}{}
			}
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
	if r.f != nil {
		if err := r.syncPendingLocked(); err != nil {
			firstErr = err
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

// RegionIndex computes world-chunk -> (region, local) coordinates with proper
// floor division for negative chunk coordinates.
func RegionIndex(cx, cz int32) (regionX, regionZ, localX, localZ int) {
	// Arithmetic shift floors toward negative infinity for negative values.
	regionX = int(cx >> 5)
	regionZ = int(cz >> 5)
	localX = int(cx) - regionX*32
	localZ = int(cz) - regionZ*32
	return
}

func regionIndex(cx, cz int32) (regionX, regionZ, localX, localZ int) {
	return RegionIndex(cx, cz)
}

// ParseRegionFileName parses an Anvil region filename of the form
// "r.<rx>.<rz>.mca" and returns its region coordinates.
func ParseRegionFileName(name string) (rx, rz int, ok bool) {
	if !strings.HasPrefix(name, "r.") || !strings.HasSuffix(name, ".mca") {
		return 0, 0, false
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(name, "r."), ".mca")
	parts := strings.Split(trimmed, ".")
	if len(parts) != 2 {
		return 0, 0, false
	}
	x, err1 := strconv.Atoi(parts[0])
	z, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return x, z, true
}

// ensure io.EOF is referenced to keep the import honest when ReadAt paths vary.
var _ = io.EOF

// (zlib helpers live in compress.go to keep this file format-focused; the
// references below are satisfied there.)
var _ = bytes.Equal
