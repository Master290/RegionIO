package nbt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// referenceEncodeMUTF8 is the canonical spec implementation using utf16.Encode
// for verifying 100% byte-identical output against the optimized encoder.
func referenceEncodeMUTF8(s string) []byte {
	var dst []byte
	for _, u := range utf16.Encode([]rune(s)) {
		switch {
		case u >= 0x0001 && u <= 0x007F:
			dst = append(dst, byte(u))
		case u == 0 || u <= 0x07FF:
			dst = append(dst,
				0xC0|byte(u>>6),
				0x80|byte(u&0x3F))
		default:
			dst = append(dst,
				0xE0|byte(u>>12),
				0x80|byte((u>>6)&0x3F),
				0x80|byte(u&0x3F))
		}
	}
	return dst
}

// buildBenchChunkCompound constructs a realistic Minecraft chunk-like NBT tree
// with ASCII block names, properties, palette entries, LongArrays, and ByteArrays.
func buildBenchChunkCompound() *Compound {
	sections := make([]Tag, 0, 16)
	blockNames := []string{
		"minecraft:air",
		"minecraft:stone",
		"minecraft:deepslate",
		"minecraft:dirt",
		"minecraft:grass_block",
		"minecraft:oak_log",
		"minecraft:oak_leaves",
		"minecraft:water",
	}
	for y := int8(-4); y < 12; y++ {
		palette := make([]Tag, 0, len(blockNames))
		for _, name := range blockNames {
			entry := NewCompound().Set("Name", String(name))
			if name == "minecraft:oak_log" {
				entry.Set("Properties", NewCompound().Set("axis", String("y")))
			} else if name == "minecraft:oak_leaves" {
				entry.Set("Properties", NewCompound().
					Set("distance", String("1")).
					Set("persistent", String("false")).
					Set("waterlogged", String("false")))
			}
			palette = append(palette, entry)
		}
		data := make(LongArray, 256)
		for i := range data {
			data[i] = int64(i)*0x123456789ABCDEF ^ int64(y)
		}
		light := make(ByteArray, 2048)
		for i := range light {
			light[i] = byte(i & 0xFF)
		}
		blockStates := NewCompound().
			Set("palette", List{ElemID: TagCompound, Elems: palette}).
			Set("data", data)
		biomes := NewCompound().
			Set("palette", List{ElemID: TagString, Elems: []Tag{String("minecraft:plains"), String("minecraft:forest")}}).
			Set("data", LongArray{1, 2, 3, 4})
		sec := NewCompound().
			Set("Y", Byte(y)).
			Set("block_states", blockStates).
			Set("biomes", biomes).
			Set("BlockLight", light).
			Set("SkyLight", light)
		sections = append(sections, sec)
	}

	hmData := make(LongArray, 37)
	for i := range hmData {
		hmData[i] = int64(i * 1023)
	}
	heightmaps := NewCompound().
		Set("MOTION_BLOCKING", hmData).
		Set("MOTION_BLOCKING_NO_LEAVES", hmData).
		Set("OCEAN_FLOOR", hmData).
		Set("WORLD_SURFACE", hmData)

	return NewCompound().
		Set("DataVersion", Int(4786)).
		Set("xPos", Int(12)).
		Set("yPos", Int(-4)).
		Set("zPos", Int(-34)).
		Set("Status", String("minecraft:full")).
		Set("LastUpdate", Long(987654321)).
		Set("InhabitedTime", Long(12345)).
		Set("isLightOn", Byte(1)).
		Set("Heightmaps", heightmaps).
		Set("sections", List{ElemID: TagCompound, Elems: sections}).
		Set("block_entities", List{ElemID: TagCompound}).
		Set("CarvingMasks", NewCompound().Set("AIR", IntArray{1, -2, 3, -4, 5, -6, 7, -8}))
}

func TestMUTF8EdgeCasesAndByteParity(t *testing.T) {
	cases := []struct {
		name string
		s    string
	}{
		{"empty", ""},
		{"single_ascii_min", "\x01"},
		{"single_ascii_max", "\x7f"},
		{"ascii_block_name", "minecraft:polished_deepslate_bricks"},
		{"single_nul", "\x00"},
		{"nul_at_start", "\x00abc"},
		{"nul_in_middle", "abc\x00def"},
		{"nul_at_end", "abc\x00"},
		{"multiple_nuls", "\x00\x00\x00"},
		{"two_byte_min", "\u0080"},
		{"two_byte_max", "\u07ff"},
		{"three_byte_min", "\u0800"},
		{"before_surrogates", "\ud7ff"},
		{"after_surrogates", "\ue000"},
		{"bmp_max", "\uffff"},
		{"supplementary_min", "\U00010000"},
		{"supplementary_emoji", "prefix 😀🔥🎮 suffix"},
		{"supplementary_max", "\U0010ffff"},
		{"mixed_all_classes", "ascii\x00café—日本語😀\uffff\x01\x7f"},
		{"long_ascii", strings.Repeat("minecraft:oak_planks,", 200)},
		{"long_non_ascii", strings.Repeat("héllo\x00世界😀", 40)},
		{"invalid_utf8_bytes", string([]byte{'a', 0xff, 0xfe, 'b', 0x80})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := referenceEncodeMUTF8(tc.s)
			got := encodeModifiedUTF8(nil, tc.s)
			if !bytes.Equal(got, want) {
				t.Fatalf("encodeModifiedUTF8(%q) mismatch:\n got=%x\nwant=%x", tc.s, got, want)
			}
			// Appending onto a non-empty prefix must preserve prefix.
			prefixed := encodeModifiedUTF8([]byte("pre:"), tc.s)
			if !bytes.HasPrefix(prefixed, []byte("pre:")) || !bytes.Equal(prefixed[4:], want) {
				t.Fatalf("encodeModifiedUTF8 with prefix mismatch")
			}
			if bytes.IndexByte(got, 0) >= 0 {
				t.Fatalf("encoded MUTF-8 contains literal NUL byte: %x", got)
			}

			dec, err := decodeModifiedUTF8(got)
			if err != nil {
				t.Fatalf("decodeModifiedUTF8(%x): %v", got, err)
			}
			// For valid UTF-8 inputs, round-trip must be exact; for invalid UTF-8,
			// Go replaces invalid bytes with RuneError identically in referenceEncodeMUTF8.
			wantDec := string([]rune(tc.s))
			if dec != wantDec {
				t.Fatalf("decode round-trip mismatch: got %q want %q", dec, wantDec)
			}
		})
	}
}

func TestMUTF8DecodeUnpairedSurrogatesAndRawNul(t *testing.T) {
	// Build MUTF-8 sequences for tricky UTF-16 unit sequences and verify exact
	// match with string(utf16.Decode(units)).
	encodeUnits := func(units ...uint16) []byte {
		var out []byte
		for _, u := range units {
			switch {
			case u >= 0x0001 && u <= 0x007F:
				out = append(out, byte(u))
			case u == 0 || u <= 0x07FF:
				out = append(out, 0xC0|byte(u>>6), 0x80|byte(u&0x3F))
			default:
				out = append(out, 0xE0|byte(u>>12), 0x80|byte((u>>6)&0x3F), 0x80|byte(u&0x3F))
			}
		}
		return out
	}

	unitCases := [][]uint16{
		{0xD800},                        // lone high surrogate at EOF
		{0xDC00},                        // lone low surrogate
		{0xD800, 'A'},                   // high surrogate followed by ASCII
		{0xD800, 0xD83D, 0xDE00},        // lone high surrogate then valid emoji pair
		{0xD83D, 0xDE00, 0xDFFF},        // valid emoji pair then lone low surrogate
		{'p', 'r', 'e', 0xD83D, 0xDE00}, // ASCII prefix + surrogate pair
		{0xDC00, 0xD800},                // reversed surrogate pair
	}
	for _, units := range unitCases {
		raw := encodeUnits(units...)
		got, err := decodeModifiedUTF8(raw)
		if err != nil {
			t.Fatalf("decodeModifiedUTF8(%x): %v", raw, err)
		}
		want := string(utf16.Decode(units))
		if got != want {
			t.Fatalf("units %x: got %q want %q", units, got, want)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("decoded string is not valid UTF-8: %q", got)
		}
	}

	// Raw 0x00 byte in input decodes to U+0000 (matching DataInputStream.readUTF).
	got, err := decodeModifiedUTF8([]byte{'a', 0x00, 'b'})
	if err != nil || got != "a\x00b" {
		t.Fatalf("raw NUL decode = (%q, %v), want (%q, nil)", got, err, "a\x00b")
	}
}

func TestMUTF8DecodeRejectsMalformed(t *testing.T) {
	badInputs := [][]byte{
		{0x80},                   // stray continuation
		{0xBF},                   // stray continuation
		{0xC0},                   // truncated 2-byte
		{0xC0, 0x00},             // bad 2nd byte
		{0xC0, 0xC0},             // bad 2nd byte
		{0xE0},                   // truncated 3-byte (1 byte)
		{0xE0, 0x80},             // truncated 3-byte (2 bytes)
		{0xE0, 0x00, 0x80},       // bad 2nd byte in 3-byte
		{0xE0, 0x80, 0x00},       // bad 3rd byte in 3-byte
		{0xF0, 0x9F, 0x98, 0x80}, // standard 4-byte UTF-8 (illegal in MUTF-8)
		{0xF8, 0x88, 0x80, 0x80}, // invalid lead byte
		{0xFF},                   // invalid lead byte
		// ASCII prefix followed by bad sequence:
		{'a', 'b', 'c', 0xC0},
		// Valid high surrogate followed by truncated sequence:
		{0xED, 0xA0, 0x80, 0xE0, 0x80},
	}
	for _, bad := range badInputs {
		if _, err := decodeModifiedUTF8(bad); !errors.Is(err, errBadMUTF8) {
			t.Errorf("decodeModifiedUTF8(%x) err = %v, want errBadMUTF8", bad, err)
		}
	}
}

func TestDecodeNestingBoundaries(t *testing.T) {
	// Nested compounds: depth == maxDecodeDepth must succeed; maxDecodeDepth+1 must fail.
	makeNestedCompounds := func(depth int) []byte {
		var buf []byte
		buf = append(buf, TagCompound)
		for i := 1; i < depth; i++ {
			buf = append(buf, TagCompound, 0, 1, 'c')
		}
		for i := 0; i < depth; i++ {
			buf = append(buf, TagEnd)
		}
		return buf
	}

	if _, err := Unmarshal(makeNestedCompounds(maxDecodeDepth)); err != nil {
		t.Fatalf("nested compounds at maxDecodeDepth (%d) failed: %v", maxDecodeDepth, err)
	}
	if _, err := Unmarshal(makeNestedCompounds(maxDecodeDepth + 1)); !errors.Is(err, errTooDeep) {
		t.Fatalf("nested compounds at maxDecodeDepth+1 err = %v, want errTooDeep", err)
	}

	// Nested lists: depth == maxDecodeDepth must succeed; maxDecodeDepth+1 must fail.
	makeNestedLists := func(depth int) []byte {
		var buf []byte
		buf = append(buf, TagList)
		for i := 1; i < depth; i++ {
			buf = append(buf, TagList, 0, 0, 0, 1)
		}
		buf = append(buf, TagEnd, 0, 0, 0, 0) // innermost empty list
		return buf
	}
	if _, err := Unmarshal(makeNestedLists(maxDecodeDepth)); err != nil {
		t.Fatalf("nested lists at maxDecodeDepth (%d) failed: %v", maxDecodeDepth, err)
	}
	if _, err := Unmarshal(makeNestedLists(maxDecodeDepth + 1)); !errors.Is(err, errTooDeep) {
		t.Fatalf("nested lists at maxDecodeDepth+1 err = %v, want errTooDeep", err)
	}
}

func TestDecodeCorruptAndEdgePayloads(t *testing.T) {
	// Empty input.
	if _, err := Unmarshal(nil); !errors.Is(err, errTruncated) {
		t.Fatalf("Unmarshal(nil) = %v, want errTruncated", err)
	}
	if _, _, err := UnmarshalNamed(nil); !errors.Is(err, errTruncated) {
		t.Fatalf("UnmarshalNamed(nil) = %v, want errTruncated", err)
	}

	// TagEnd root.
	tag, n, err := UnmarshalPrefix([]byte{TagEnd, 0x99})
	if err != nil || tag != nil || n != 1 {
		t.Fatalf("UnmarshalPrefix(TagEnd) = (%v, %d, %v), want (nil, 1, nil)", tag, n, err)
	}
	name, tag, err := UnmarshalNamed([]byte{TagEnd})
	if err != nil || name != "" || tag != nil {
		t.Fatalf("UnmarshalNamed(TagEnd) = (%q, %v, %v), want (\"\", nil, nil)", name, tag, err)
	}

	// Unknown root tag ID.
	if _, err := Unmarshal([]byte{0x7F}); !errors.Is(err, errBadTag) {
		t.Fatalf("Unmarshal(0x7F) = %v, want errBadTag", err)
	}

	// Non-empty list with TagEnd element type.
	if _, err := Unmarshal([]byte{TagList, TagEnd, 0, 0, 0, 1, 0}); !errors.Is(err, errBadTag) {
		t.Fatalf("non-empty TagEnd list err = %v, want errBadTag", err)
	}

	// Non-empty list with invalid element type ID must reject before allocating.
	badList := make([]byte, 6+100)
	badList[0] = TagList
	badList[1] = 0x7F
	binary.BigEndian.PutUint32(badList[2:6], 100)
	if _, err := Unmarshal(badList); !errors.Is(err, errBadTag) {
		t.Fatalf("invalid elemID list err = %v, want errBadTag", err)
	}

	// Truncated list claiming 100 TagLong elements with only 100 bytes remaining (< 800).
	shortLongList := make([]byte, 6+100)
	shortLongList[0] = TagList
	shortLongList[1] = TagLong
	binary.BigEndian.PutUint32(shortLongList[2:6], 100)
	if _, err := Unmarshal(shortLongList); !errors.Is(err, errTruncated) {
		t.Fatalf("short TagLong list err = %v, want errTruncated", err)
	}

	// Negative list length.
	if _, err := Unmarshal([]byte{TagList, TagByte, 0xFF, 0xFF, 0xFF, 0xFF}); !errors.Is(err, errNegativeLen) {
		t.Fatalf("negative list length err = %v, want errNegativeLen", err)
	}

	// UnmarshalPrefix returns exact consumed length when trailing bytes follow.
	enc := Marshal(NewCompound().Set("a", Int(7)))
	withTrail := append(append([]byte(nil), enc...), 0xDE, 0xAD, 0xBE, 0xEF)
	dec, consumed, err := UnmarshalPrefix(withTrail)
	if err != nil {
		t.Fatalf("UnmarshalPrefix(withTrail): %v", err)
	}
	if consumed != len(enc) {
		t.Fatalf("UnmarshalPrefix consumed %d, want %d", consumed, len(enc))
	}
	if !bytes.Equal(Marshal(dec), enc) {
		t.Fatal("UnmarshalPrefix decoded different payload")
	}

	// Full chunk-like compound round-trip and truncation check on first/last slices.
	chunk := buildBenchChunkCompound()
	chunkBytes := Marshal(chunk)
	chunkDec, err := Unmarshal(chunkBytes)
	if err != nil {
		t.Fatalf("Unmarshal(chunk): %v", err)
	}
	if !bytes.Equal(Marshal(chunkDec), chunkBytes) {
		t.Fatal("chunk compound round-trip byte mismatch")
	}
	for _, cut := range []int{0, 1, 10, len(chunkBytes) / 2, len(chunkBytes) - 1} {
		if _, err := Unmarshal(chunkBytes[:cut]); err == nil {
			t.Fatalf("expected error decoding truncated chunk (%d/%d)", cut, len(chunkBytes))
		}
	}
}

func TestMarshalErrConcurrentRace(t *testing.T) {
	shared := buildBenchChunkCompound()
	wantUnnamed, err := MarshalErr(shared)
	if err != nil {
		t.Fatalf("MarshalErr: %v", err)
	}
	wantNamed, err := MarshalNamedErr("Level", shared)
	if err != nil {
		t.Fatalf("MarshalNamedErr: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				got, err := MarshalErr(shared)
				if err != nil {
					t.Errorf("MarshalErr: %v", err)
					return
				}
				if !bytes.Equal(got, wantUnnamed) {
					t.Error("concurrent MarshalErr byte mismatch")
					return
				}
				gotNamed, err := MarshalNamedErr("Level", shared)
				if err != nil {
					t.Errorf("MarshalNamedErr: %v", err)
					return
				}
				if !bytes.Equal(gotNamed, wantNamed) {
					t.Error("concurrent MarshalNamedErr byte mismatch")
					return
				}
				dec, err := Unmarshal(got)
				if err != nil {
					t.Errorf("Unmarshal: %v", err)
					return
				}
				if dec.(*Compound).Len() != shared.Len() {
					t.Error("decoded compound len mismatch")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkEncodeMUTF8ASCII(b *testing.B) {
	const s = "minecraft:polished_deepslate_bricks"
	var dst [64]byte
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = encodeModifiedUTF8(dst[:0], s)
	}
}

func BenchmarkEncodeMUTF8NonASCII(b *testing.B) {
	const s = "café\x00日本語😀minecraft:stone"
	var dst [128]byte
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = encodeModifiedUTF8(dst[:0], s)
	}
}

func BenchmarkDecodeMUTF8ASCII(b *testing.B) {
	enc := encodeModifiedUTF8(nil, "minecraft:polished_deepslate_bricks")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := decodeModifiedUTF8(enc)
		if err != nil || len(s) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeMUTF8NonASCII(b *testing.B) {
	enc := encodeModifiedUTF8(nil, "café\x00日本語😀minecraft:stone")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := decodeModifiedUTF8(enc)
		if err != nil || len(s) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkMarshalChunkLike(b *testing.B) {
	chunk := buildBenchChunkCompound()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := MarshalErr(chunk)
		if err != nil || len(out) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkUnmarshalChunkLike(b *testing.B) {
	chunk := buildBenchChunkCompound()
	raw := Marshal(chunk)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tag, err := Unmarshal(raw)
		if err != nil || tag == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMarshalNamedChunkLike(b *testing.B) {
	chunk := buildBenchChunkCompound()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := MarshalNamedErr("Level", chunk)
		if err != nil || len(out) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkUnmarshalNamedChunkLike(b *testing.B) {
	chunk := buildBenchChunkCompound()
	raw := MarshalNamed("Level", chunk)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, tag, err := UnmarshalNamed(raw)
		if err != nil || tag == nil {
			b.Fatal(err)
		}
	}
}
