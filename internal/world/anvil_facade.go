package world

import (
	"bytes"

	"regionio/internal/nbt"
	"regionio/internal/world/anvil"
)

// anvil_facade.go preserves 100% backwards-compatible exported and internal
// symbols in package world after extracting the Anvil .mca/.mcc container,
// pooled codecs, refcounted LRU region pool, and SimpleBitStorage bit-packing
// into the leaf package internal/world/anvil.

// RegionFile is an open Anvil .mca/.mcc region container.
type RegionFile = anvil.RegionFile

// RegionChunkWrite describes one chunk payload in a batched region write.
type RegionChunkWrite = anvil.RegionChunkWrite

// ErrChunkNotFound is returned when a chunk is absent from a region file.
var ErrChunkNotFound = anvil.ErrChunkNotFound

// ErrChunkPayloadTooLarge is returned when a compressed Anvil chunk payload
// exceeds MaxChunkDecompressedBytes.
var ErrChunkPayloadTooLarge = anvil.ErrChunkPayloadTooLarge

// OpenRegion opens (creating if needed) r.<regionX>.<regionZ>.mca under dir.
func OpenRegion(dir string, regionX, regionZ int) (*RegionFile, error) {
	return anvil.OpenRegion(dir, regionX, regionZ)
}

// ExternalChunkPath returns the canonical Anvil external chunk path
// (<dir>/c.<cx>.<cz>.mcc) for oversized chunks exceeding 255 inline sectors.
func ExternalChunkPath(dir string, cx, cz int32) string {
	return anvil.ExternalChunkPath(dir, cx, cz)
}

const (
	sectorSize                = anvil.SectorSize
	headerSectors             = anvil.HeaderSectors
	chunksPerRegion           = anvil.ChunksPerRegion
	compressionZlib           = anvil.CompressionZlib
	maxPooledCodecBufCap      = anvil.MaxPooledCodecBufCap
	maxChunkDecompressedBytes = anvil.MaxChunkDecompressedBytes
	defaultMaxOpenRegions     = anvil.DefaultMaxOpenRegions
	regionKindChunk           = anvil.RegionKindChunk
	regionKindEntity          = anvil.RegionKindEntity
	regionKindPOI             = anvil.RegionKindPOI
)

func regionIndex(cx, cz int32) (regionX, regionZ, localX, localZ int) {
	return anvil.RegionIndex(cx, cz)
}

func parseRegionFileName(name string) (rx, rz int, ok bool) {
	return anvil.ParseRegionFileName(name)
}

func acquireCodecBuf() *bytes.Buffer                      { return anvil.AcquireCodecBuf() }
func releaseCodecBuf(buf *bytes.Buffer)                   { anvil.ReleaseCodecBuf(buf) }
func zlibDeflateInto(dst *bytes.Buffer, src []byte) error { return anvil.ZlibDeflateInto(dst, src) }
func zlibDeflate(src []byte) ([]byte, error)              { return anvil.ZlibDeflate(src) }
func zlibInflate(src []byte) ([]byte, error)              { return anvil.ZlibInflate(src) }
func gzipInflateInto(dst *bytes.Buffer, src []byte) error { return anvil.GzipInflateInto(dst, src) }

func packHeightmapLongs(h *[256]uint16) nbt.LongArray { return anvil.PackHeightmapLongs(h) }
func blockStorageBits(paletteSize int) int            { return anvil.BlockStorageBits(paletteSize) }
func biomeStorageBits(paletteSize int) int            { return anvil.BiomeStorageBits(paletteSize) }
func packMapped(indices []uint16, bits int) nbt.LongArray {
	return anvil.PackMapped(indices, bits)
}
func appendHeightmapLongsBE(dst []byte, h *[256]uint16) []byte {
	return anvil.AppendHeightmapLongsBE(dst, h)
}
func appendPackedLongsBE(dst []byte, indices []uint16, bits int) []byte {
	return anvil.AppendPackedLongsBE(dst, indices, bits)
}
func validatePackedData(entries, bits int, data nbt.LongArray) error {
	return anvil.ValidatePackedData(entries, bits, data)
}
func unpackIndices(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	return anvil.UnpackIndices(dst, ids, data, bits)
}
func unpackIndicesBytes(dst []uint16, ids []uint16, raw []byte, bits int) error {
	return anvil.UnpackIndicesBytes(dst, ids, raw, bits)
}
