package nbt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

// TestGoldenHelloWorld checks the canonical NBT example: a named-root compound
// {"hello world": {"name": "Bananrama"}}.
func TestGoldenHelloWorld(t *testing.T) {
	root := NewCompound().Set("name", String("Bananrama"))
	got := MarshalNamed("hello world", root)

	want := []byte{
		0x0a, 0x00, 0x0b, // TAG_Compound, name len 11
		'h', 'e', 'l', 'l', 'o', ' ', 'w', 'o', 'r', 'l', 'd',
		0x08, 0x00, 0x04, 'n', 'a', 'm', 'e', // TAG_String, name len 4
		0x00, 0x09, // string len 9
		'B', 'a', 'n', 'a', 'n', 'r', 'a', 'm', 'a',
		0x00, // TAG_End
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("golden mismatch:\n got=%x\nwant=%x", got, want)
	}
}

// TestNetworkRootHasNoName verifies the 1.20.2+ network root omits the name.
func TestNetworkRootHasNoName(t *testing.T) {
	got := Marshal(NewCompound().Set("a", Byte(1)))
	want := []byte{
		0x0a,                  // TAG_Compound (no name)
		0x01, 0x00, 0x01, 'a', // TAG_Byte, name len 1
		0x01, // value 1
		0x00, // TAG_End
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("network root mismatch:\n got=%x\nwant=%x", got, want)
	}
}

// TestRoundTrip encodes a richly-nested compound and decodes it back.
func TestRoundTrip(t *testing.T) {
	root := NewCompound().
		Set("b", Byte(-7)).
		Set("s", Short(300)).
		Set("i", Int(-123456)).
		Set("l", Long(1<<40)).
		Set("f", Float(3.5)).
		Set("d", Double(-2.25)).
		Set("str", String("héllo")).
		Set("bytes", ByteArray{1, 2, 3}).
		Set("ints", IntArray{10, -20, 30}).
		Set("longs", LongArray{1, 2}).
		Set("list", List{ElemID: TagInt, Elems: []Tag{Int(1), Int(2), Int(3)}}).
		Set("empty", List{ElemID: TagString}).
		Set("nested", NewCompound().Set("x", String("y")))

	enc := Marshal(root)
	dec, err := Unmarshal(enc)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	reenc := Marshal(dec)
	if !bytes.Equal(enc, reenc) {
		t.Fatalf("round-trip bytes differ:\n first=%x\nsecond=%x", enc, reenc)
	}
}

// TestModifiedUTF8 round-trips strings including NUL and supplementary chars.
func TestModifiedUTF8(t *testing.T) {
	cases := []string{
		"",
		"plain ascii",
		"with\x00nul",
		"café — français",
		"emoji 😀 supplementary",
	}
	for _, s := range cases {
		enc := encodeModifiedUTF8(nil, s)
		// NUL must be escaped as 0xC0 0x80, never a literal zero byte.
		if bytes.IndexByte(enc, 0) >= 0 {
			t.Fatalf("encoding of %q contains a literal NUL byte", s)
		}
		dec, err := decodeModifiedUTF8(enc)
		if err != nil {
			t.Fatalf("decode %q: %v", s, err)
		}
		if dec != s {
			t.Fatalf("round-trip mismatch: got %q want %q", dec, s)
		}
	}
}

// TestDecodeNamedRoundTrip checks the named-format decode path.
func TestDecodeNamedRoundTrip(t *testing.T) {
	root := NewCompound().Set("k", Int(42))
	enc := MarshalNamed("root", root)
	name, dec, err := UnmarshalNamed(enc)
	if err != nil {
		t.Fatalf("unmarshal named: %v", err)
	}
	if name != "root" {
		t.Fatalf("root name = %q, want %q", name, "root")
	}
	if !reflect.DeepEqual(Marshal(dec), Marshal(root)) {
		t.Fatal("named decode produced different tree")
	}
}

// TestTruncatedInput ensures the decoder rejects short buffers without panic.
func TestTruncatedInput(t *testing.T) {
	enc := Marshal(NewCompound().Set("x", Long(1)))
	for n := 0; n < len(enc); n++ {
		if _, err := Unmarshal(enc[:n]); err == nil {
			t.Fatalf("expected error decoding %d/%d bytes", n, len(enc))
		}
	}
}

func TestDecodeRejectsOversizedArraysWithoutPanicking(t *testing.T) {
	for _, id := range []byte{TagByteArray, TagIntArray, TagLongArray} {
		input := []byte{id, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(input[1:], ^uint32(0))
		if _, err := Unmarshal(input); err == nil {
			t.Errorf("tag %d: accepted negative array length", id)
		}
	}
}

func TestDecodeRejectsArrayLargerThanInput(t *testing.T) {
	input := []byte{TagLongArray, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 1}
	if _, err := Unmarshal(input); err == nil {
		t.Fatal("accepted two-long array with one long of input")
	}
}

func TestDecodeNestingLimit(t *testing.T) {
	input := []byte{TagList}
	for i := 0; i <= maxDecodeDepth; i++ {
		input = append(input, TagList, 0, 0, 0, 1)
	}
	input = append(input, TagByte, 0, 0, 0, 1, 0)
	if _, err := Unmarshal(input); err == nil {
		t.Fatal("accepted NBT deeper than the decoder limit")
	}
}

func FuzzUnmarshalNeverPanics(f *testing.F) {
	f.Add(Marshal(NewCompound().Set("value", Int(42))))
	f.Add([]byte{TagLongArray, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, input []byte) {
		_, _ = Unmarshal(input)
	})
}

type unknownTestTag struct{}

func (unknownTestTag) ID() byte { return 0x7f }

func TestMarshalErrRejectsOversizedStrings(t *testing.T) {
	// Exactly 65535 ASCII bytes is the maximum valid NBT string length.
	maxStr := strings.Repeat("a", 65535)
	enc, err := MarshalErr(String(maxStr))
	if err != nil {
		t.Fatalf("MarshalErr(65535 bytes): %v", err)
	}
	dec, err := Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal(65535 bytes): %v", err)
	}
	if string(dec.(String)) != maxStr {
		t.Fatalf("round-trip 65535-byte string length = %d, want 65535", len(dec.(String)))
	}

	// 65536 ASCII bytes must return ErrStringTooLong instead of silently truncating via uint16.
	if _, err := MarshalErr(String(strings.Repeat("a", 65536))); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MarshalErr(65536 ASCII) = %v, want ErrStringTooLong", err)
	}

	// Supplementary runes expand to 6 bytes each in modified UTF-8 (11000 * 6 = 66000 > 65535).
	if _, err := MarshalErr(String(strings.Repeat("😀", 11000))); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MarshalErr(11000 emoji) = %v, want ErrStringTooLong", err)
	}

	// Oversized compound key.
	c := NewCompound().Set(strings.Repeat("k", 65536), Byte(1))
	if _, err := MarshalErr(c); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MarshalErr(oversized key) = %v, want ErrStringTooLong", err)
	}

	// Oversized named root name.
	if _, err := MarshalNamedErr(strings.Repeat("r", 65536), NewCompound()); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MarshalNamedErr(oversized root name) = %v, want ErrStringTooLong", err)
	}
}

func TestMarshalErrRejectsInvalidAndUnsupportedTags(t *testing.T) {
	if _, err := MarshalErr(unknownTestTag{}); !errors.Is(err, ErrUnsupportedTag) {
		t.Fatalf("MarshalErr(unknownTag) = %v, want ErrUnsupportedTag", err)
	}
	if _, err := MarshalNamedErr("root", unknownTestTag{}); !errors.Is(err, ErrUnsupportedTag) {
		t.Fatalf("MarshalNamedErr(unknownTag) = %v, want ErrUnsupportedTag", err)
	}
	if _, err := MarshalErr(nil); !errors.Is(err, ErrNilTag) {
		t.Fatalf("MarshalErr(nil) = %v, want ErrNilTag", err)
	}
	var nilComp *Compound
	if _, err := MarshalErr(nilComp); !errors.Is(err, ErrNilTag) {
		t.Fatalf("MarshalErr(nil *Compound) = %v, want ErrNilTag", err)
	}
	var nilList *List
	if _, err := MarshalErr(nilList); !errors.Is(err, ErrNilTag) {
		t.Fatalf("MarshalErr(nil *List) = %v, want ErrNilTag", err)
	}
	if _, err := MarshalErr(NewCompound().Set("x", nil)); !errors.Is(err, ErrNilTag) {
		t.Fatalf("MarshalErr(compound with nil value) = %v, want ErrNilTag", err)
	}
	if _, err := MarshalErr(List{ElemID: TagInt, Elems: []Tag{String("wrong")}}); !errors.Is(err, ErrListElemType) {
		t.Fatalf("MarshalErr(mismatched list elem) = %v, want ErrListElemType", err)
	}

	// Pointer *List should encode identically to value List.
	ptrList := &List{ElemID: TagInt, Elems: []Tag{Int(1), Int(2)}}
	enc, err := MarshalErr(NewCompound().Set("nums", ptrList))
	if err != nil {
		t.Fatalf("MarshalErr(*List): %v", err)
	}
	dec, err := Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal(*List): %v", err)
	}
	gotList, ok := dec.(*Compound).Get("nums")
	if !ok || len(gotList.(List).Elems) != 2 {
		t.Fatalf("decoded *List = %+v, ok=%v", gotList, ok)
	}
}

func TestCompoundThresholdTransitions(t *testing.T) {
	// Empty NewCompound and zero-value Compound behave identically.
	for _, c := range []*Compound{NewCompound(), {}} {
		if c.Len() != 0 || c.Keys() != nil {
			t.Fatalf("empty compound Len=%d Keys=%v, want 0/nil", c.Len(), c.Keys())
		}
		if _, ok := c.Get("missing"); ok {
			t.Fatal("empty compound reported present key")
		}
		if c.idx != nil {
			t.Fatal("empty compound unexpectedly allocated index map")
		}
	}

	c := NewCompound()
	wantKeys := make([]string, 0, 24)
	wantVals := make(map[string]Int, 24)

	// Fill up to compoundIndexThreshold: must remain linear (no idx map).
	for i := 0; i < compoundIndexThreshold; i++ {
		k := fmt.Sprintf("k%02d", i)
		c.Set(k, Int(int32(i)))
		wantKeys = append(wantKeys, k)
		wantVals[k] = Int(int32(i))
		if c.idx != nil {
			t.Fatalf("compound built idx map early at len=%d (threshold=%d)", c.Len(), compoundIndexThreshold)
		}
	}

	// Overwrite first, middle, and last keys in linear mode: order and len stay exact.
	for _, i := range []int{0, compoundIndexThreshold / 2, compoundIndexThreshold - 1} {
		k := fmt.Sprintf("k%02d", i)
		v := Int(int32(1000 + i))
		c.Set(k, v)
		wantVals[k] = v
	}
	if c.idx != nil {
		t.Fatal("overwrite in linear mode should not build idx map")
	}
	if !reflect.DeepEqual(c.Keys(), wantKeys) {
		t.Fatalf("linear keys = %v, want %v", c.Keys(), wantKeys)
	}

	// Cross the threshold: idx map must be built lazily and preserve all entries.
	for i := compoundIndexThreshold; i < 24; i++ {
		k := fmt.Sprintf("k%02d", i)
		c.Set(k, Int(int32(i)))
		wantKeys = append(wantKeys, k)
		wantVals[k] = Int(int32(i))
		if c.idx == nil {
			t.Fatalf("compound did not build idx map at len=%d", c.Len())
		}
	}

	// Overwrite both pre-threshold and post-threshold keys in indexed mode.
	for _, i := range []int{0, 3, compoundIndexThreshold, 23} {
		k := fmt.Sprintf("k%02d", i)
		v := Int(int32(2000 + i))
		c.Set(k, v)
		wantVals[k] = v
	}
	if c.Len() != len(wantKeys) || !reflect.DeepEqual(c.Keys(), wantKeys) {
		t.Fatalf("indexed keys = %v (len %d), want %v", c.Keys(), c.Len(), wantKeys)
	}
	for k, want := range wantVals {
		got, ok := c.Get(k)
		if !ok || got != want {
			t.Fatalf("Get(%q) = (%v, %v), want (%v, true)", k, got, ok, want)
		}
	}
	if _, ok := c.Get("nonexistent"); ok {
		t.Fatal("Get(nonexistent) returned true")
	}

	// Round-trip compounds across sizes spanning below, at, and above the threshold.
	for _, size := range []int{0, 1, 2, compoundIndexThreshold - 1, compoundIndexThreshold, compoundIndexThreshold + 1, 20} {
		orig := NewCompound()
		for i := 0; i < size; i++ {
			orig.Set(fmt.Sprintf("field_%d", i), Int(int32(i*3-10)))
		}
		enc := Marshal(orig)
		decTag, err := Unmarshal(enc)
		if err != nil {
			t.Fatalf("Unmarshal(size=%d): %v", size, err)
		}
		dec := decTag.(*Compound)
		if dec.Len() != size {
			t.Fatalf("size=%d: decoded Len=%d", size, dec.Len())
		}
		if size > 0 && !reflect.DeepEqual(dec.Keys(), orig.Keys()) {
			t.Fatalf("size=%d: keys=%v want=%v", size, dec.Keys(), orig.Keys())
		}
		if (size > compoundIndexThreshold) != (dec.idx != nil) {
			t.Fatalf("size=%d: dec.idx!=nil is %v, want %v", size, dec.idx != nil, size > compoundIndexThreshold)
		}
		if !bytes.Equal(Marshal(dec), enc) {
			t.Fatalf("size=%d: round-trip bytes mismatch", size)
		}
	}
}

func TestUnmarshalCompoundDuplicateKeysPreserveFirstOrder(t *testing.T) {
	// Helper to emit raw wire bytes for a compound with duplicate keys.
	encodeEntries := func(entries []struct {
		k string
		v Int
	}) []byte {
		var raw []byte
		raw = append(raw, TagCompound)
		for _, e := range entries {
			raw = append(raw, TagInt)
			raw = binary.BigEndian.AppendUint16(raw, uint16(len(e.k)))
			raw = append(raw, e.k...)
			raw = binary.BigEndian.AppendUint32(raw, uint32(e.v))
		}
		raw = append(raw, TagEnd)
		return raw
	}

	// Case 1: <= threshold unique keys even with > threshold wire entries.
	smallDup := encodeEntries([]struct {
		k string
		v Int
	}{
		{"a", 1}, {"b", 2}, {"a", 10}, {"c", 3}, {"b", 20},
		{"a", 100}, {"d", 4}, {"e", 5}, {"f", 6}, {"c", 30},
	})
	decTag, err := Unmarshal(smallDup)
	if err != nil {
		t.Fatalf("Unmarshal(smallDup): %v", err)
	}
	dec := decTag.(*Compound)
	wantOrder := []string{"a", "b", "c", "d", "e", "f"}
	if !reflect.DeepEqual(dec.Keys(), wantOrder) {
		t.Fatalf("smallDup keys = %v, want %v", dec.Keys(), wantOrder)
	}
	if v, _ := dec.Get("a"); v != Int(100) {
		t.Fatalf("smallDup[a] = %v, want 100", v)
	}
	if v, _ := dec.Get("b"); v != Int(20) {
		t.Fatalf("smallDup[b] = %v, want 20", v)
	}
	if v, _ := dec.Get("c"); v != Int(30) {
		t.Fatalf("smallDup[c] = %v, want 30", v)
	}

	// Case 2: > threshold unique keys with duplicates before and after spill.
	var largeEntries []struct {
		k string
		v Int
	}
	var wantLargeOrder []string
	for i := 0; i < 12; i++ {
		k := fmt.Sprintf("k%d", i)
		largeEntries = append(largeEntries, struct {
			k string
			v Int
		}{k, Int(int32(i))})
		wantLargeOrder = append(wantLargeOrder, k)
	}
	largeEntries = append(largeEntries,
		struct {
			k string
			v Int
		}{"k0", 900},
		struct {
			k string
			v Int
		}{"k11", 911},
	)
	decLargeTag, err := Unmarshal(encodeEntries(largeEntries))
	if err != nil {
		t.Fatalf("Unmarshal(largeDup): %v", err)
	}
	decLarge := decLargeTag.(*Compound)
	if !reflect.DeepEqual(decLarge.Keys(), wantLargeOrder) {
		t.Fatalf("largeDup keys = %v, want %v", decLarge.Keys(), wantLargeOrder)
	}
	if v, _ := decLarge.Get("k0"); v != Int(900) {
		t.Fatalf("largeDup[k0] = %v, want 900", v)
	}
	if v, _ := decLarge.Get("k11"); v != Int(911) {
		t.Fatalf("largeDup[k11] = %v, want 911", v)
	}
}

func TestUnmarshalInterningAndPrimitiveSafety(t *testing.T) {
	negZeroF := Float(math.Float32frombits(0x80000000))
	negZeroD := Double(math.Float64frombits(0x8000000000000000))

	root := NewCompound().
		// Interned keys and interned string values.
		Set("Name", String("minecraft:stone")).
		Set("Status", String("minecraft:full")).
		Set("Properties", NewCompound().
			Set("axis", String("y")).
			Set("waterlogged", String("false")).
			Set("facing", String("north")).
			Set("custom_prop", String("custom_value_xyz"))).
		// Empty and non-ASCII strings.
		Set("empty_str", String("")).
		Set("unicode_key_café", String("héllo 😀\x00world")).
		// Primitive edge values (cached boundaries + uncached + signed zeros).
		Set("b_min", Byte(-128)).
		Set("b_zero", Byte(0)).
		Set("b_max", Byte(127)).
		Set("s_below", Short(cachedShortMin-1)).
		Set("s_min", Short(cachedShortMin)).
		Set("s_max", Short(cachedShortMax)).
		Set("s_above", Short(cachedShortMax+1)).
		Set("i_below", Int(cachedIntMin-1)).
		Set("i_min", Int(cachedIntMin)).
		Set("i_neg1", Int(-1)).
		Set("i_max", Int(cachedIntMax)).
		Set("i_above", Int(cachedIntMax+1)).
		Set("l_neg", Long(-1)).
		Set("l_zero", Long(0)).
		Set("l_max", Long(cachedLongMax)).
		Set("l_above", Long(cachedLongMax+1)).
		Set("f_zero", Float(0)).
		Set("f_negzero", negZeroF).
		Set("f_one", Float(1)).
		Set("f_five", Float(5)).
		Set("f_twenty", Float(20)).
		Set("f_fly", Float(0.05)).
		Set("f_walk", Float(0.1)).
		Set("f_other", Float(-12.375)).
		Set("d_zero", Double(0)).
		Set("d_negzero", negZeroD).
		Set("d_other", Double(42.125)).
		// Empty arrays and lists.
		Set("empty_ba", ByteArray{}).
		Set("empty_ia", IntArray{}).
		Set("empty_la", LongArray{}).
		Set("empty_list", List{ElemID: TagCompound})

	// Test both Unmarshal and UnmarshalNamed, mutating input bytes in place after decoding.
	for _, named := range []bool{false, true} {
		var raw []byte
		if named {
			raw = MarshalNamed("Level", root)
		} else {
			raw = Marshal(root)
		}
		origCopy := append([]byte(nil), raw...)

		var decTag Tag
		var decName string
		var err error
		if named {
			decName, decTag, err = UnmarshalNamed(raw)
		} else {
			decTag, err = Unmarshal(raw)
		}
		if err != nil {
			t.Fatalf("named=%v decode failed: %v", named, err)
		}

		// Clobber every byte of the input slice; decoded strings/arrays must remain untouched.
		for i := range raw {
			raw[i] = 'X'
		}

		if named && decName != "Level" {
			t.Fatalf("root name corrupted after input mutation: %q", decName)
		}
		dec := decTag.(*Compound)

		// Verify negative zero sign bits survived caching checks.
		gotNegF, _ := dec.Get("f_negzero")
		if math.Float32bits(float32(gotNegF.(Float))) != 0x80000000 {
			t.Fatalf("f_negzero bits = %#x, want 0x80000000", math.Float32bits(float32(gotNegF.(Float))))
		}
		gotNegD, _ := dec.Get("d_negzero")
		if math.Float64bits(float64(gotNegD.(Double))) != 0x8000000000000000 {
			t.Fatalf("d_negzero bits = %#x, want 0x8000000000000000", math.Float64bits(float64(gotNegD.(Double))))
		}

		var reenc []byte
		if named {
			reenc = MarshalNamed(decName, dec)
		} else {
			reenc = Marshal(dec)
		}
		if !bytes.Equal(reenc, origCopy) {
			t.Fatalf("named=%v round-trip mismatch after mutating input buffer", named)
		}
	}
}

func TestUnmarshalDecodedSlabSliceIsolation(t *testing.T) {
	// Decode a large chunk-like compound so decoder slabs are active.
	raw := Marshal(buildBenchChunkCompound())
	orig := append([]byte(nil), raw...)

	decTag, err := Unmarshal(raw)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	root := decTag.(*Compound)
	secListTag, ok := root.Get("sections")
	if !ok {
		t.Fatal("missing sections")
	}
	secList := secListTag.(List)
	if len(secList.Elems) < 2 {
		t.Fatal("expected multiple sections")
	}

	// Snapshot section[1] before mutating section[0] and its palette entries.
	sec1Before := Marshal(secList.Elems[1])

	// Mutate section[0] and every small sub-compound inside it by appending new keys.
	sec0 := secList.Elems[0].(*Compound)
	sec0.Set("extra_section_key", Int(12345))
	bs0, _ := sec0.Get("block_states")
	bs0.(*Compound).Set("extra_bs_key", String("mutated"))
	pal0, _ := bs0.(*Compound).Get("palette")
	pal0List := pal0.(List)
	for _, elem := range pal0List.Elems {
		elem.(*Compound).Set("extra_pal_key", Byte(7))
	}
	// Appending to a slab-backed List.Elems must not overwrite neighboring slices.
	_ = append(pal0List.Elems, NewCompound().Set("injected", Int(1)))

	// Verify section[1] was completely unaffected by mutations to section[0].
	sec1After := Marshal(secList.Elems[1])
	if !bytes.Equal(sec1Before, sec1After) {
		t.Fatal("mutating section[0] corrupted sibling section[1] via slab aliasing")
	}

	// Verify appending to empty decoded containers does not pollute future decodes.
	emptyRaw := Marshal(NewCompound().
		Set("ba", ByteArray{}).
		Set("ia", IntArray{}).
		Set("la", LongArray{}).
		Set("ls", List{ElemID: TagInt}))
	e1, err := Unmarshal(emptyRaw)
	if err != nil {
		t.Fatalf("Unmarshal(emptyRaw): %v", err)
	}
	ec1 := e1.(*Compound)
	ba, _ := ec1.Get("ba")
	ia, _ := ec1.Get("ia")
	la, _ := ec1.Get("la")
	ls, _ := ec1.Get("ls")
	_ = append(ba.(ByteArray), 1, 2, 3)
	_ = append(ia.(IntArray), 4, 5)
	_ = append(la.(LongArray), 6, 7)
	_ = append(ls.(List).Elems, Int(8))

	e2, err := Unmarshal(emptyRaw)
	if err != nil {
		t.Fatalf("Unmarshal(emptyRaw #2): %v", err)
	}
	if !bytes.Equal(Marshal(e2), emptyRaw) {
		t.Fatal("empty container mutation polluted subsequent Unmarshal")
	}
	_ = orig
}

func TestUnmarshalMalformedInputs(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want error
	}{
		{"truncated_byte", []byte{TagByte}, errTruncated},
		{"truncated_short", []byte{TagShort, 0x01}, errTruncated},
		{"truncated_int", []byte{TagInt, 0, 1, 2}, errTruncated},
		{"truncated_long", []byte{TagLong, 0, 1, 2, 3, 4, 5, 6}, errTruncated},
		{"truncated_float", []byte{TagFloat, 0, 1}, errTruncated},
		{"truncated_double", []byte{TagDouble, 0, 1, 2, 3}, errTruncated},
		{"truncated_string_len", []byte{TagString, 0x00}, errTruncated},
		{"truncated_string_body", []byte{TagString, 0x00, 0x05, 'a', 'b'}, errTruncated},
		{"bad_mutf8_string_value", []byte{TagString, 0x00, 0x01, 0xFF}, errBadMUTF8},
		{"bad_mutf8_compound_key", []byte{TagCompound, TagByte, 0x00, 0x01, 0xFF, 0x00, TagEnd}, errBadMUTF8},
		{"compound_missing_end", []byte{TagCompound, TagByte, 0x00, 0x01, 'a', 0x01}, errTruncated},
		{"compound_bad_child_tag", []byte{TagCompound, 0x7F, 0x00, 0x01, 'a', TagEnd}, errBadTag},
		{"truncated_byte_array_len", []byte{TagByteArray, 0, 0}, errTruncated},
		{"truncated_byte_array_body", []byte{TagByteArray, 0, 0, 0, 4, 1, 2}, errTruncated},
		{"truncated_int_array_body", []byte{TagIntArray, 0, 0, 0, 2, 0, 0, 0, 1, 0, 0}, errTruncated},
		{"truncated_long_array_body", []byte{TagLongArray, 0, 0, 0, 1, 0, 0, 0, 0}, errTruncated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Unmarshal(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("Unmarshal(%x) err = %v, want %v", tc.raw, err, tc.want)
			}
		})
	}

	// UnmarshalNamed with truncated root name and malformed MUTF-8 root name.
	if _, _, err := UnmarshalNamed([]byte{TagCompound, 0x00, 0x04, 'a', 'b'}); !errors.Is(err, errTruncated) {
		t.Fatalf("UnmarshalNamed(truncated root name) = %v, want errTruncated", err)
	}
	if _, _, err := UnmarshalNamed([]byte{TagCompound, 0x00, 0x01, 0xFF, TagEnd}); !errors.Is(err, errBadMUTF8) {
		t.Fatalf("UnmarshalNamed(bad MUTF-8 root name) = %v, want errBadMUTF8", err)
	}
	// Empty list with out-of-range elemID (not in emptyListTags table) still decodes safely.
	tag, err := Unmarshal([]byte{TagList, 0x7F, 0, 0, 0, 0})
	if err != nil {
		t.Fatalf("Unmarshal(empty list unknown elemID): %v", err)
	}
	l := tag.(List)
	if l.ElemID != 0x7F || len(l.Elems) != 0 || l.Elems == nil {
		t.Fatalf("empty list = %#v, want ElemID=0x7F non-nil empty Elems", l)
	}
}
