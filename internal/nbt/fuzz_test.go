package nbt

import (
	"encoding/binary"
	"testing"
)

func makeEmptyCompoundListBombSeed(count uint32) []byte {
	wire := make([]byte, 1+1+4+count)
	wire[0] = TagList
	wire[1] = TagCompound
	binary.BigEndian.PutUint32(wire[2:6], count)
	return wire
}

func makeDeepNestedCompoundSeed(depth int) []byte {
	// Each level: TagCompound(0x0A) + keyLen(0x00, 0x01) + 'a' -> nested compound; terminate with TagEnd(0x00).
	out := make([]byte, 0, depth*4+2)
	out = append(out, TagCompound)
	for i := 0; i < depth; i++ {
		out = append(out, TagCompound, 0x00, 0x01, 'a')
	}
	for i := 0; i <= depth; i++ {
		out = append(out, TagEnd)
	}
	return out
}

func makeDeepNestedListSeed(depth int) []byte {
	out := make([]byte, 0, depth*6+2)
	out = append(out, TagList)
	for i := 0; i < depth; i++ {
		out = append(out, TagList, 0, 0, 0, 1)
	}
	out = append(out, TagByte, 0, 0, 0, 0)
	return out
}

func FuzzUnmarshalNamedAndQuota(f *testing.F) {
	// Minimal & valid seeds covering every tag type (both unnamed and named).
	f.Add([]byte{})
	f.Add([]byte{TagEnd})
	full := NewCompound().
		Set("b", Byte(-5)).
		Set("s", Short(1234)).
		Set("i", Int(-99999)).
		Set("l", Long(1234567890123)).
		Set("f", Float(3.14)).
		Set("d", Double(2.718281828)).
		Set("ba", ByteArray{1, 2, 3}).
		Set("str", String("hello\x00world🌍")).
		Set("ia", IntArray{10, -20, 30}).
		Set("la", LongArray{100, -200}).
		Set("list", List{ElemID: TagString, Elems: []Tag{String("x"), String("y")}}).
		Set("nested", NewCompound().Set("ok", Byte(1)))
	f.Add(Marshal(full))
	f.Add(MarshalNamed("root", full))

	// DoS & malformed seeds.
	f.Add(makeEmptyCompoundListBombSeed(4096))
	f.Add(makeDeepNestedCompoundSeed(maxDecodeDepth + 8))
	f.Add(makeDeepNestedListSeed(maxDecodeDepth + 8))
	// Negative array/list lengths.
	f.Add([]byte{TagByteArray, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{TagIntArray, 0x80, 0x00, 0x00, 0x00})
	f.Add([]byte{TagLongArray, 0xff, 0xff, 0xff, 0xfe})
	f.Add([]byte{TagList, TagCompound, 0xff, 0xff, 0xff, 0xff})
	// Invalid tag IDs & truncated strings.
	f.Add([]byte{0x7f, 0x00, 0x00})
	f.Add([]byte{TagString, 0xff, 0xff, 'a', 'b'})
	// Modified UTF-8 edge cases (NUL 0xC0 0x80, lone surrogate, truncated multi-byte).
	f.Add([]byte{TagString, 0x00, 0x02, 0xc0, 0x80})
	f.Add([]byte{TagString, 0x00, 0x03, 0xed, 0xa0, 0x80})
	f.Add([]byte{TagString, 0x00, 0x06, 0xed, 0xa0, 0xbd, 0xed, 0xb8, 0x80})
	f.Add([]byte{TagString, 0x00, 0x02, 0xe0, 0x80})

	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 64*1024 {
			return
		}

		// 1. Strict network quota path (64 KiB) + round-trip safety.
		tag, consumed, err := UnmarshalPrefixWithQuota(input, 64*1024)
		if err == nil {
			if consumed <= 0 || consumed > len(input) {
				t.Fatalf("invalid consumed=%d for input len=%d", consumed, len(input))
			}
			if tag != nil {
				reencoded := Marshal(tag)
				if _, err2 := UnmarshalWithQuota(reencoded, NetworkMaxBytes); err2 != nil {
					t.Fatalf("re-encoded Marshal(tag) failed UnmarshalWithQuota: %v", err2)
				}
			}
		}

		// 2. Full vanilla 2 MiB network quota path.
		_, _ = UnmarshalWithQuota(input, NetworkMaxBytes)

		// 3. Classic named-root Anvil path (skip inputs exceeding 16 KiB to avoid
		// deliberate empty-compound list heap amplification during fast fuzz loops).
		if len(input) <= 16*1024 {
			_, _, _ = UnmarshalNamed(input)
		}

		// 4. Modified UTF-8 decoder directly.
		_, _ = decodeModifiedUTF8(input)
	})
}
