package anvil

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"

	"regionio/internal/nbt"
)

// bitpack.go implements SimpleBitStorage bit-width rules, packing, validation,
// and unpacking for chunk heightmaps, block-state palettes, and biome palettes
// in both nbt.LongArray and raw big-endian byte layouts.

// BitsFor returns the bits needed to index n distinct values (0 when n <= 1).
func BitsFor(n int) int {
	if n <= 1 {
		return 0
	}
	return bits.Len(uint(n - 1))
}

// PackHeightmapLongs packs 256 9-bit heightmap values into an NBT LongArray
// (7 per long, 37 longs total) using vanilla's SimpleBitStorage layout.
func PackHeightmapLongs(h *[256]uint16) nbt.LongArray {
	longs := make(nbt.LongArray, 37)
	for l := 0; l < 36; l++ {
		base := l * 7
		longs[l] = int64(uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54)
	}
	longs[36] = int64(uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27)
	return longs
}

// blockStorageBits is Strategy$1.getConfigurationForPaletteSize(...).bitsInStorage()
// for a block palette: nothing at all for a single entry, and never fewer than
// four bits otherwise. Vanilla's tableswitch sends bit counts 1 through 4 all to
// the same four-bit linear configuration, so a palette of 2..16 states is stored
// four bits wide even though two would fit. Packing it tighter, as we did,
// produces a long array of the wrong length and vanilla refuses the section.
func BlockStorageBits(paletteSize int) int {
	b := BitsFor(paletteSize)
	if b > 0 && b < 4 {
		return 4
	}
	return b
}

// BiomeStorageBits is Strategy$2.getConfigurationForPaletteSize(...).bitsInStorage()
// for a biome palette, where there is no 4-bit floor: the width is ceil(log2(size)).
func BiomeStorageBits(paletteSize int) int { return BitsFor(paletteSize) }

// PackMapped packs palette indices into a long array at the given bit width,
// with no value spanning a long boundary — vanilla's SimpleBitStorage layout.
// A width of zero means the container carries no data array at all.
func PackMapped(indices []uint16, bits int) nbt.LongArray {
	if bits < 1 || bits > 64 {
		return nil
	}
	perLong := 64 / bits
	numLongs := (len(indices) + perLong - 1) / perLong
	longs := make(nbt.LongArray, numLongs)
	switch bits {
	case 4:
		full := len(indices) / 16
		for l := 0; l < full; l++ {
			m := indices[l*16 : l*16+16 : l*16+16]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<4 | uint64(m[2])<<8 | uint64(m[3])<<12 |
				uint64(m[4])<<16 | uint64(m[5])<<20 | uint64(m[6])<<24 | uint64(m[7])<<28 |
				uint64(m[8])<<32 | uint64(m[9])<<36 | uint64(m[10])<<40 | uint64(m[11])<<44 |
				uint64(m[12])<<48 | uint64(m[13])<<52 | uint64(m[14])<<56 | uint64(m[15])<<60)
		}
		if i := full * 16; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+4 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	case 5:
		full := len(indices) / 12
		for l := 0; l < full; l++ {
			m := indices[l*12 : l*12+12 : l*12+12]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<5 | uint64(m[2])<<10 | uint64(m[3])<<15 |
				uint64(m[4])<<20 | uint64(m[5])<<25 | uint64(m[6])<<30 | uint64(m[7])<<35 |
				uint64(m[8])<<40 | uint64(m[9])<<45 | uint64(m[10])<<50 | uint64(m[11])<<55)
		}
		if i := full * 12; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+5 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	case 6:
		full := len(indices) / 10
		for l := 0; l < full; l++ {
			m := indices[l*10 : l*10+10 : l*10+10]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<6 | uint64(m[2])<<12 | uint64(m[3])<<18 |
				uint64(m[4])<<24 | uint64(m[5])<<30 | uint64(m[6])<<36 | uint64(m[7])<<42 |
				uint64(m[8])<<48 | uint64(m[9])<<54)
		}
		if i := full * 10; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+6 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	}
	i := 0
	uBits := uint(bits)
	for l := range longs {
		var word uint64
		shift := uint(0)
		for end := min(i+perLong, len(indices)); i < end; i++ {
			word |= uint64(indices[i]) << shift
			shift += uBits
		}
		longs[l] = int64(word)
	}
	return longs
}

// AppendHeightmapLongsBE appends a length-prefixed big-endian 37-long heightmap
// payload directly to dst.
func AppendHeightmapLongsBE(dst []byte, h *[256]uint16) []byte {
	dst = slices.Grow(dst, 4+37*8)
	dst = binary.BigEndian.AppendUint32(dst, 37)
	off := len(dst)
	dst = dst[:off+37*8]
	out := dst[off:]
	for l := 0; l < 36; l++ {
		base := l * 7
		w := uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54
		binary.BigEndian.PutUint64(out[l*8:], w)
	}
	w36 := uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27
	binary.BigEndian.PutUint64(out[36*8:], w36)
	return dst
}

// AppendPackedLongsBE appends a length-prefixed big-endian SimpleBitStorage
// long array directly to dst.
func AppendPackedLongsBE(dst []byte, indices []uint16, bits int) []byte {
	if bits < 1 || bits > 64 {
		return binary.BigEndian.AppendUint32(dst, 0)
	}
	perLong := 64 / bits
	numLongs := (len(indices) + perLong - 1) / perLong
	dst = slices.Grow(dst, 4+numLongs*8)
	dst = binary.BigEndian.AppendUint32(dst, uint32(numLongs))
	off := len(dst)
	dst = dst[:off+numLongs*8]
	out := dst[off:]

	switch bits {
	case 4:
		full := len(indices) / 16
		for l := 0; l < full; l++ {
			m := indices[l*16 : l*16+16 : l*16+16]
			w := uint64(m[0]) | uint64(m[1])<<4 | uint64(m[2])<<8 | uint64(m[3])<<12 |
				uint64(m[4])<<16 | uint64(m[5])<<20 | uint64(m[6])<<24 | uint64(m[7])<<28 |
				uint64(m[8])<<32 | uint64(m[9])<<36 | uint64(m[10])<<40 | uint64(m[11])<<44 |
				uint64(m[12])<<48 | uint64(m[13])<<52 | uint64(m[14])<<56 | uint64(m[15])<<60
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 16; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+4 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	case 5:
		full := len(indices) / 12
		for l := 0; l < full; l++ {
			m := indices[l*12 : l*12+12 : l*12+12]
			w := uint64(m[0]) | uint64(m[1])<<5 | uint64(m[2])<<10 | uint64(m[3])<<15 |
				uint64(m[4])<<20 | uint64(m[5])<<25 | uint64(m[6])<<30 | uint64(m[7])<<35 |
				uint64(m[8])<<40 | uint64(m[9])<<45 | uint64(m[10])<<50 | uint64(m[11])<<55
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 12; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+5 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	case 6:
		full := len(indices) / 10
		for l := 0; l < full; l++ {
			m := indices[l*10 : l*10+10 : l*10+10]
			w := uint64(m[0]) | uint64(m[1])<<6 | uint64(m[2])<<12 | uint64(m[3])<<18 |
				uint64(m[4])<<24 | uint64(m[5])<<30 | uint64(m[6])<<36 | uint64(m[7])<<42 |
				uint64(m[8])<<48 | uint64(m[9])<<54
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 10; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+6 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	}

	i := 0
	uBits := uint(bits)
	for l := 0; l < numLongs; l++ {
		var word uint64
		shift := uint(0)
		for end := min(i+perLong, len(indices)); i < end; i++ {
			word |= uint64(indices[i]) << shift
			shift += uBits
		}
		binary.BigEndian.PutUint64(out[l*8:], word)
	}
	return dst
}

// ValidatePackedData checks that data has the exact SimpleBitStorage long count
// required for entries values at width bits.
func ValidatePackedData(entries, bits int, data nbt.LongArray) error {
	if bits < 1 || bits > 64 {
		return fmt.Errorf("invalid bit width %d for packed data", bits)
	}
	if entries < 0 {
		return fmt.Errorf("invalid negative entry count %d", entries)
	}
	perLong := 64 / bits
	want := (entries + perLong - 1) / perLong
	if len(data) != want {
		return fmt.Errorf("packed data has %d longs, want %d", len(data), want)
	}
	return nil
}

func findInvalidPaletteIndex(w uint64, perLong, count int, uBits uint, mask uint64, palLen int) error {
	for k := 0; k < perLong && k < count; k++ {
		idx := int(w & mask)
		w >>= uBits
		if idx >= palLen {
			return fmt.Errorf("palette index %d out of range %d", idx, palLen)
		}
	}
	return nil
}

// UnpackIndices reverses PackMapped: fills dst with palette IDs using the
// packed long array.
func UnpackIndices(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	if bits < 1 || bits > 64 {
		return fmt.Errorf("invalid bit width %d for packed data", bits)
	}
	perLong := 64 / bits
	needLongs := (len(dst) + perLong - 1) / perLong
	if len(data) < needLongs {
		return unpackIndicesGeneric(dst, ids, data, bits)
	}
	palLen := len(ids)

	switch bits {
	case 4:
		var lut [16]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 16; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 16
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*16 : l*16+16 : l*16+16]
			v := lut[w&0xF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>4)&0xF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>8)&0xF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>12)&0xF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>16)&0xF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>20)&0xF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>24)&0xF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>28)&0xF]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>32)&0xF]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>36)&0xF]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>40)&0xF]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>44)&0xF]
			bad |= v
			d[11] = uint16(v)
			v = lut[(w>>48)&0xF]
			bad |= v
			d[12] = uint16(v)
			v = lut[(w>>52)&0xF]
			bad |= v
			d[13] = uint16(v)
			v = lut[(w>>56)&0xF]
			bad |= v
			d[14] = uint16(v)
			v = lut[(w>>60)&0xF]
			bad |= v
			d[15] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 16, 16, 4, 0xF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 16; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0xF)
				w >>= 4
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 5:
		var lut [32]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 32; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 12
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*12 : l*12+12 : l*12+12]
			v := lut[w&0x1F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>5)&0x1F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>10)&0x1F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>15)&0x1F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>20)&0x1F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>25)&0x1F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>30)&0x1F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>35)&0x1F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>40)&0x1F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>45)&0x1F]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>50)&0x1F]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>55)&0x1F]
			bad |= v
			d[11] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 12, 12, 5, 0x1F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 12; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0x1F)
				w >>= 5
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 6:
		var lut [64]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 64; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 10
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*10 : l*10+10 : l*10+10]
			v := lut[w&0x3F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>6)&0x3F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>12)&0x3F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>18)&0x3F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>24)&0x3F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>30)&0x3F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>36)&0x3F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>42)&0x3F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>48)&0x3F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>54)&0x3F]
			bad |= v
			d[9] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 10, 10, 6, 0x3F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 10; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0x3F)
				w >>= 6
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 8:
		var lut [256]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 256; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 8
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*8 : l*8+8 : l*8+8]
			v := lut[w&0xFF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>8)&0xFF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>16)&0xFF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>24)&0xFF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>32)&0xFF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>40)&0xFF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>48)&0xFF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>56)&0xFF]
			bad |= v
			d[7] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 8, 8, 8, 0xFF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 8; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0xFF)
				w >>= 8
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil
	}
	return unpackIndicesGeneric(dst, ids, data, bits)
}

func unpackIndicesGeneric(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	if len(dst) == 0 {
		return nil
	}
	perLong := 64 / bits
	mask := uint64(1)<<uint(bits) - 1
	uBits := uint(bits)
	palLen := uint(len(ids))
	i := 0
	for _, word := range data {
		w := uint64(word)
		end := i + perLong
		if end > len(dst) {
			end = len(dst)
		}
		for ; i < end; i++ {
			idx := uint(w & mask)
			w >>= uBits
			if idx >= palLen {
				return fmt.Errorf("palette index %d out of range %d", idx, len(ids))
			}
			dst[i] = ids[idx]
		}
		if i == len(dst) {
			return nil
		}
	}
	return fmt.Errorf("packed data holds %d entries, want %d", i, len(dst))
}

// unpackIndicesBytes unpacks palette indices directly from big-endian packed
// int64 bytes (as stored in an NBT TagLongArray) into dst without allocating an
// intermediate nbt.LongArray.
// UnpackIndicesBytes unpacks palette indices directly from big-endian packed
// 64-bit long bytes (e.g. from raw NBT LongArray bytes) without allocating a
// temporary nbt.LongArray.
func UnpackIndicesBytes(dst []uint16, ids []uint16, raw []byte, bits int) error {
	if bits < 1 || bits > 64 {
		return fmt.Errorf("invalid bit width %d for packed data", bits)
	}
	if len(raw)%8 != 0 {
		return fmt.Errorf("packed byte length %d is not a multiple of 8", len(raw))
	}
	perLong := 64 / bits
	wantLongs := (len(dst) + perLong - 1) / perLong
	numLongs := len(raw) / 8
	if numLongs != wantLongs {
		return fmt.Errorf("packed data has %d longs, want %d", numLongs, wantLongs)
	}
	palLen := len(ids)

	switch bits {
	case 4:
		var lut [16]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 16; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 16
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*16 : l*16+16 : l*16+16]
			v := lut[w&0xF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>4)&0xF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>8)&0xF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>12)&0xF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>16)&0xF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>20)&0xF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>24)&0xF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>28)&0xF]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>32)&0xF]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>36)&0xF]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>40)&0xF]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>44)&0xF]
			bad |= v
			d[11] = uint16(v)
			v = lut[(w>>48)&0xF]
			bad |= v
			d[12] = uint16(v)
			v = lut[(w>>52)&0xF]
			bad |= v
			d[13] = uint16(v)
			v = lut[(w>>56)&0xF]
			bad |= v
			d[14] = uint16(v)
			v = lut[(w>>60)&0xF]
			bad |= v
			d[15] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 16, 16, 4, 0xF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 16; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0xF)
				w >>= 4
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 5:
		var lut [32]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 32; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 12
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*12 : l*12+12 : l*12+12]
			v := lut[w&0x1F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>5)&0x1F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>10)&0x1F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>15)&0x1F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>20)&0x1F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>25)&0x1F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>30)&0x1F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>35)&0x1F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>40)&0x1F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>45)&0x1F]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>50)&0x1F]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>55)&0x1F]
			bad |= v
			d[11] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 12, 12, 5, 0x1F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 12; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0x1F)
				w >>= 5
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 6:
		var lut [64]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 64; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 10
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*10 : l*10+10 : l*10+10]
			v := lut[w&0x3F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>6)&0x3F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>12)&0x3F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>18)&0x3F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>24)&0x3F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>30)&0x3F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>36)&0x3F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>42)&0x3F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>48)&0x3F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>54)&0x3F]
			bad |= v
			d[9] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 10, 10, 6, 0x3F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 10; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0x3F)
				w >>= 6
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 8:
		var lut [256]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 256; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 8
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*8 : l*8+8 : l*8+8]
			v := lut[w&0xFF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>8)&0xFF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>16)&0xFF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>24)&0xFF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>32)&0xFF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>40)&0xFF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>48)&0xFF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>56)&0xFF]
			bad |= v
			d[7] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 8, 8, 8, 0xFF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 8; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0xFF)
				w >>= 8
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil
	}

	mask := uint64(1)<<uint(bits) - 1
	uBits := uint(bits)
	uPalLen := uint(palLen)
	i := 0
	for l := 0; l < numLongs; l++ {
		w := binary.BigEndian.Uint64(raw[l*8:])
		end := i + perLong
		if end > len(dst) {
			end = len(dst)
		}
		for ; i < end; i++ {
			idx := uint(w & mask)
			w >>= uBits
			if idx >= uPalLen {
				return fmt.Errorf("palette index %d out of range %d", idx, palLen)
			}
			dst[i] = ids[idx]
		}
	}
	return nil
}
