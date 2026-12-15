package anvil

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"regionio/internal/nbt"
)

// FuzzAnvilDecodeAndRegionParse fuzzes Anvil filename parsing, chunk payload
// decompression (zlib/gzip/raw + zip-bomb cap), and .mca header/chunk record
// decoding on arbitrary or hostile bytes. It asserts zero panics and strict
// adherence to MaxChunkDecompressedBytes.
func FuzzAnvilDecodeAndRegionParse(f *testing.F) {
	validZlib, err := ZlibDeflate([]byte("regionio-anvil-fuzz-payload"))
	if err != nil {
		f.Fatalf("seed zlib deflate: %v", err)
	}
	var gzipBuf bytes.Buffer
	gw := gzip.NewWriter(&gzipBuf)
	_, _ = gw.Write([]byte("regionio-anvil-gzip-payload"))
	_ = gw.Close()
	validGzip := gzipBuf.Bytes()

	// Compact .mca seed representation: first 16 bytes populate the first 4
	// location-table entries of an 8 KiB Anvil header, and remaining bytes
	// form sector 2+ chunk record data (with optional short-file mode when <16B).
	validRec := make([]byte, 5+len(validZlib))
	binary.BigEndian.PutUint32(validRec[0:4], uint32(1+len(validZlib)))
	validRec[4] = compressionZlib
	copy(validRec[5:], validZlib)

	validSeed := make([]byte, 16+len(validRec))
	binary.BigEndian.PutUint32(validSeed[0:4], (2<<8)|1)
	copy(validSeed[16:], validRec)

	hostileSeed := make([]byte, 16+8)
	binary.BigEndian.PutUint32(hostileSeed[0:4], (2<<8)|1)
	binary.BigEndian.PutUint32(hostileSeed[4:8], (2<<8)|255)
	binary.BigEndian.PutUint32(hostileSeed[8:12], (1<<8)|1) // points into header
	binary.BigEndian.PutUint32(hostileSeed[12:16], 0xFFFFFFFF)
	binary.BigEndian.PutUint32(hostileSeed[16:20], 0xFFFFFFFF) // huge record length
	hostileSeed[20] = compressionExternalFlag | compressionZlib

	// Seed corpus covering valid, boundary, and malformed inputs.
	f.Add("r.0.0.mca", byte(compressionZlib), validZlib, validSeed)
	f.Add("r.-1.-2.mca", byte(compressionGzip), validGzip, hostileSeed)
	f.Add("r.999999999999999999999.0.mca", byte(compressionNone), []byte("raw"), []byte{0, 1, 2})
	f.Add("r.0.0.mcc", byte(compressionExternalFlag|compressionZlib), []byte{0x78, 0x9c, 0x00}, make([]byte, 16))
	f.Add("../r.0.0.mca", byte(99), []byte{}, []byte{})
	f.Add("", byte(0), []byte{0x1f, 0x8b, 0x08}, []byte{0x00, 0x00, 0x02, 0x01})

	workDir := f.TempDir()
	var mcaBuf [3 * SectorSize]byte

	f.Fuzz(func(t *testing.T, name string, rawCompByte byte, payload []byte, mcaSpec []byte) {
		// 1. ParseRegionFileName must never panic and must be deterministic.
		rx, rz, ok := ParseRegionFileName(name)
		if ok {
			if rx2, rz2, ok2 := ParseRegionFileName(name); !ok2 || rx2 != rx || rz2 != rz {
				t.Fatalf("ParseRegionFileName(%q) non-deterministic", name)
			}
		}

		// 2. Payload decompression codecs must never panic and must never exceed MaxChunkDecompressedBytes.
		if len(payload) <= 32*1024 {
			codec := rawCompByte &^ compressionExternalFlag
			var dst bytes.Buffer
			if err := decodeChunkPayloadInto(&dst, codec, rawCompByte, payload); err == nil {
				if dst.Len() > MaxChunkDecompressedBytes {
					t.Fatalf("decodeChunkPayloadInto exceeded cap: %d > %d", dst.Len(), MaxChunkDecompressedBytes)
				}
			}
			if out, err := ZlibInflate(payload); err == nil {
				if len(out) > MaxChunkDecompressedBytes {
					t.Fatalf("ZlibInflate exceeded cap: %d > %d", len(out), MaxChunkDecompressedBytes)
				}
			}
			dst.Reset()
			if err := GzipInflateInto(&dst, payload); err == nil {
				if dst.Len() > MaxChunkDecompressedBytes {
					t.Fatalf("GzipInflateInto exceeded cap: %d > %d", dst.Len(), MaxChunkDecompressedBytes)
				}
			}
		}

		// 3. OpenRegion + ReadChunk on crafted .mca file bytes.
		var rawMCA []byte
		if len(mcaSpec) < 16 {
			// Short / truncated .mca file path.
			rawMCA = mcaSpec
		} else {
			clear(mcaBuf[:])
			copy(mcaBuf[0:16], mcaSpec[0:16])
			recData := mcaSpec[16:]
			if len(recData) > SectorSize {
				recData = recData[:SectorSize]
			}
			copy(mcaBuf[2*SectorSize:], recData)
			rawMCA = mcaBuf[:]
		}

		mcaPath := filepath.Join(workDir, "r.0.0.mca")
		if err := os.WriteFile(mcaPath, rawMCA, 0o600); err != nil {
			t.Fatalf("write temp mca: %v", err)
		}
		rf, err := OpenRegion(workDir, 0, 0)
		if err != nil {
			return
		}
		defer func() { _ = rf.Close() }()

		for _, slot := range [][2]int{{0, 0}, {1, 0}, {2, 0}, {3, 0}, {-1, 0}, {32, 0}} {
			out, rerr := rf.ReadChunk(slot[0], slot[1])
			if rerr == nil && len(out) > MaxChunkDecompressedBytes {
				t.Fatalf("ReadChunk(%d,%d) exceeded cap: %d > %d", slot[0], slot[1], len(out), MaxChunkDecompressedBytes)
			}
		}
	})
}

// FuzzSimpleBitStorage fuzzes SimpleBitStorage bit-width calculations,
// validation, packing, and unpacking (both nbt.LongArray and raw big-endian
// bytes) with malformed/DoS-shaped inputs and checks round-trip fidelity on
// valid configurations.
func FuzzSimpleBitStorage(f *testing.F) {
	// Compact seeds covering Minecraft widths (4, 5, 6, 8, 9, 15), edge widths
	// (0, 1, 64, 65, -1), truncated slices, non-multiple-of-8 byte lengths, and
	// out-of-range palette indices.
	f.Add(4, 16, 64, make([]byte, 4*8))
	f.Add(5, 32, 64, make([]byte, 6*8))
	f.Add(6, 64, 64, make([]byte, 7*8))
	f.Add(8, 256, 64, make([]byte, 8*8))
	f.Add(9, 300, 64, make([]byte, 10*8))
	f.Add(15, 512, 64, make([]byte, 16*8))
	f.Add(0, 1, 64, []byte{})
	f.Add(-1, 0, -5, []byte{1, 2, 3})
	f.Add(65, 10, 64, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add(64, 2, 8, bytes.Repeat([]byte{0xff}, 8*8))
	f.Add(4, 3, 17, []byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde}) // not multiple of 8

	f.Fuzz(func(t *testing.T, bits int, palSize int, entries int, raw []byte) {
		// 1. Bit-width helpers must never panic for any palette size.
		_ = BitsFor(palSize)
		_ = BlockStorageBits(palSize)
		_ = BiomeStorageBits(palSize)

		// Bound fuzz allocation sizes so every iteration stays fast and memory-safe.
		if len(raw) > 4096 {
			raw = raw[:4096]
		}
		boundedEntries := entries
		if boundedEntries > 512 {
			boundedEntries = 512
		}
		boundedPal := palSize
		if boundedPal < 0 {
			boundedPal = 0
		}
		if boundedPal > 512 {
			boundedPal = 512
		}

		// Construct nbt.LongArray view of raw bytes (truncated to whole longs).
		longCount := len(raw) / 8
		longs := make(nbt.LongArray, longCount)
		for i := 0; i < longCount; i++ {
			longs[i] = int64(binary.BigEndian.Uint64(raw[i*8:]))
		}

		// 2. ValidatePackedData must never panic for any (entries, bits, longs).
		valErr := ValidatePackedData(entries, bits, longs)

		// 3. UnpackIndices & UnpackIndicesBytes must never panic on arbitrary/hostile input.
		if boundedEntries >= 0 {
			palette := make([]uint16, boundedPal)
			for i := range palette {
				palette[i] = uint16((i*37 + 13) & 0xFFFF)
			}
			dstLongs := make([]uint16, boundedEntries)
			dstBytes := make([]uint16, boundedEntries)

			errLongs := UnpackIndices(dstLongs, palette, longs, bits)
			errBytes := UnpackIndicesBytes(dstBytes, palette, raw, bits)

			// When len(raw) is an exact multiple of 8 and ValidatePackedData succeeded,
			// UnpackIndices and UnpackIndicesBytes must agree on success/error and output.
			if len(raw)%8 == 0 && boundedEntries == entries && valErr == nil {
				if (errLongs == nil) != (errBytes == nil) {
					t.Fatalf("unpack parity mismatch (bits=%d pal=%d entries=%d): longs=%v bytes=%v",
						bits, boundedPal, boundedEntries, errLongs, errBytes)
				}
				if errLongs == nil && !slices.Equal(dstLongs, dstBytes) {
					t.Fatalf("unpacked values differ between LongArray and raw bytes (bits=%d)", bits)
				}
			}
		}

		// 4. Round-trip invariant: PackMapped + AppendPackedLongsBE -> UnpackIndices + UnpackIndicesBytes.
		if bits >= 1 && bits <= 16 && boundedEntries >= 0 && boundedPal >= 1 {
			maxIdx := boundedPal
			if bits < 16 {
				if capIdx := 1 << uint(bits); capIdx < maxIdx {
					maxIdx = capIdx
				}
			}
			palette := make([]uint16, boundedPal)
			for i := range palette {
				palette[i] = uint16((i*53 + 7) & 0xFFFF)
			}
			indices := make([]uint16, boundedEntries)
			want := make([]uint16, boundedEntries)
			for i := 0; i < boundedEntries; i++ {
				var idx int
				if len(raw) > 0 {
					idx = int(raw[i%len(raw)]) % maxIdx
				} else {
					idx = i % maxIdx
				}
				indices[i] = uint16(idx)
				want[i] = palette[idx]
			}

			packedLongs := PackMapped(indices, bits)
			if err := ValidatePackedData(boundedEntries, bits, packedLongs); err != nil {
				t.Fatalf("ValidatePackedData failed on PackMapped output (bits=%d entries=%d): %v", bits, boundedEntries, err)
			}

			packedBE := AppendPackedLongsBE(nil, indices, bits)
			if len(packedBE) != 4+len(packedLongs)*8 {
				t.Fatalf("AppendPackedLongsBE len=%d, want %d", len(packedBE), 4+len(packedLongs)*8)
			}
			if gotCount := int(binary.BigEndian.Uint32(packedBE[:4])); gotCount != len(packedLongs) {
				t.Fatalf("AppendPackedLongsBE count=%d, want %d", gotCount, len(packedLongs))
			}

			gotLongs := make([]uint16, boundedEntries)
			if err := UnpackIndices(gotLongs, palette, packedLongs, bits); err != nil {
				t.Fatalf("UnpackIndices round-trip error (bits=%d entries=%d): %v", bits, boundedEntries, err)
			}
			if !slices.Equal(gotLongs, want) {
				t.Fatalf("UnpackIndices round-trip mismatch (bits=%d entries=%d)", bits, boundedEntries)
			}

			gotBytes := make([]uint16, boundedEntries)
			if err := UnpackIndicesBytes(gotBytes, palette, packedBE[4:], bits); err != nil {
				t.Fatalf("UnpackIndicesBytes round-trip error (bits=%d entries=%d): %v", bits, boundedEntries, err)
			}
			if !slices.Equal(gotBytes, want) {
				t.Fatalf("UnpackIndicesBytes round-trip mismatch (bits=%d entries=%d)", bits, boundedEntries)
			}
		}
	})
}
