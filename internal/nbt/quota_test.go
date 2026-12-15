package nbt

import (
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestUnmarshalPrefixWithQuotaValid(t *testing.T) {
	root := NewCompound().
		Set("id", String("minecraft:stone")).
		Set("count", Int(64)).
		Set("flags", Byte(1)).
		Set("arr", ByteArray{1, 2, 3, 4}).
		Set("list", List{ElemID: TagString, Elems: []Tag{String("a"), String("b")}})

	raw := Marshal(root)
	withTrailing := append(append([]byte(nil), raw...), 0xDE, 0xAD)

	got, consumed, err := UnmarshalPrefixWithQuota(withTrailing, NetworkMaxBytes)
	if err != nil {
		t.Fatalf("UnmarshalPrefixWithQuota: %v", err)
	}
	if consumed != len(raw) {
		t.Fatalf("consumed = %d, want %d", consumed, len(raw))
	}
	c, ok := got.(*Compound)
	if !ok || c.Len() != 5 {
		t.Fatalf("decoded root = %#v, want 5-entry Compound", got)
	}
}

func TestUnmarshalPrefixWithQuotaRejectsNonPositiveBudget(t *testing.T) {
	raw := Marshal(NewCompound().Set("x", Byte(1)))
	for _, limit := range []int64{0, -1, -100} {
		if _, _, err := UnmarshalPrefixWithQuota(raw, limit); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("limit=%d err = %v, want ErrQuotaExceeded", limit, err)
		}
	}
}

func TestUnmarshalPrefixWithQuotaBlocksEmptyCompoundListBomb(t *testing.T) {
	// A 100 KiB wire payload encoding a TagList of 100,000 empty TagCompounds
	// (1 byte 0x00 per element on wire) would amplify to >6 MiB of Go heap if
	// decoded without a quota.
	const count = 100_000
	wire := make([]byte, 1+1+4+count)
	wire[0] = TagList
	wire[1] = TagCompound
	binary.BigEndian.PutUint32(wire[2:6], count)
	// Remaining bytes are all 0x00 (TagEnd for each empty Compound).

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	_, _, err := UnmarshalPrefixWithQuota(wire, NetworkMaxBytes)

	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("NBT bomb err = %v, want ErrQuotaExceeded", err)
	}
	var allocs uint64
	if after.TotalAlloc >= before.TotalAlloc {
		allocs = after.TotalAlloc - before.TotalAlloc
	}
	// Quota must abort well before allocating full 100k compounds (~6-12 MiB).
	if allocs > 4*1024*1024 {
		t.Fatalf("NBT bomb allocated %d bytes before failing (want <= 4 MiB)", allocs)
	}
}

func TestUnmarshalPrefixWithQuotaBlocksStringAndArrayAmplification(t *testing.T) {
	// String exceeding small quota must fail before decoding.
	bigStr := Marshal(String(strings.Repeat("A", 4096)))
	if _, err := UnmarshalWithQuota(bigStr, 1024); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("string quota err = %v, want ErrQuotaExceeded", err)
	}

	// ByteArray exceeding quota must fail before allocating array.
	bigArr := Marshal(ByteArray(make([]byte, 4096)))
	if _, err := UnmarshalWithQuota(bigArr, 1024); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("bytearray quota err = %v, want ErrQuotaExceeded", err)
	}

	// LongArray exceeding quota must fail before allocating array.
	bigLongs := Marshal(LongArray(make([]int64, 512)))
	if _, err := UnmarshalWithQuota(bigLongs, 1024); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("longarray quota err = %v, want ErrQuotaExceeded", err)
	}
}

func TestUnmarshalNamedUnaffectedForWorldIO(t *testing.T) {
	// Verify WorldIO's UnmarshalNamed path still decodes payloads larger than
	// NetworkMaxBytes (2 MiB) without hitting any network quota.
	largeChunkPayload := make(ByteArray, int(NetworkMaxBytes)+64*1024)
	largeChunkPayload[0] = 0x42
	largeChunkPayload[len(largeChunkPayload)-1] = 0x99

	raw := MarshalNamed("", NewCompound().Set("Blocks", largeChunkPayload))
	name, tag, err := UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed(>2 MiB) failed: %v", err)
	}
	if name != "" {
		t.Fatalf("root name = %q, want empty", name)
	}
	c, ok := tag.(*Compound)
	if !ok {
		t.Fatalf("root tag = %T, want *Compound", tag)
	}
	ba, ok := c.Get("Blocks")
	if !ok {
		t.Fatal("missing Blocks entry")
	}
	got := ba.(ByteArray)
	if len(got) != len(largeChunkPayload) || got[0] != 0x42 || got[len(got)-1] != 0x99 {
		t.Fatalf("decoded large ByteArray mismatch: len=%d", len(got))
	}
}
