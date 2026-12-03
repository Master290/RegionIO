package protocol

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
)

func TestVarIntAndVarLongEdgeCases(t *testing.T) {
	varIntCases := []struct {
		v    int32
		want []byte
	}{
		{0, []byte{0x00}},
		{1, []byte{0x01}},
		{127, []byte{0x7f}},
		{128, []byte{0x80, 0x01}},
		{255, []byte{0xff, 0x01}},
		{16383, []byte{0xff, 0x7f}},
		{16384, []byte{0x80, 0x80, 0x01}},
		{25565, []byte{0xdd, 0xc7, 0x01}},
		{2097151, []byte{0xff, 0xff, 0x7f}},
		{2097152, []byte{0x80, 0x80, 0x80, 0x01}},
		{268435455, []byte{0xff, 0xff, 0xff, 0x7f}},
		{268435456, []byte{0x80, 0x80, 0x80, 0x80, 0x01}},
		{math.MaxInt32, []byte{0xff, 0xff, 0xff, 0xff, 0x07}},
		{-1, []byte{0xff, 0xff, 0xff, 0xff, 0x0f}},
		{math.MinInt32, []byte{0x80, 0x80, 0x80, 0x80, 0x08}},
	}

	for _, tc := range varIntCases {
		got := AppendVarInt(nil, tc.v)
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("AppendVarInt(%d) = %x, want %x", tc.v, got, tc.want)
		}
		if VarIntLen(tc.v) != len(tc.want) {
			t.Fatalf("VarIntLen(%d) = %d, want %d", tc.v, VarIntLen(tc.v), len(tc.want))
		}

		// Via Reader.VarInt
		r := NewReader(got)
		rv, err := r.VarInt()
		if err != nil || rv != tc.v || r.Remaining() != 0 {
			t.Fatalf("Reader.VarInt(%x) = (%d, %v, rem=%d), want (%d, nil, 0)", got, rv, err, r.Remaining(), tc.v)
		}

		// Via ReadVarInt(bufio.Reader)
		bv, n, err := ReadVarInt(bufio.NewReader(bytes.NewReader(got)))
		if err != nil || bv != tc.v || n != len(tc.want) {
			t.Fatalf("ReadVarInt(%x) = (%d, %d, %v), want (%d, %d, nil)", got, bv, n, err, tc.v, len(tc.want))
		}
	}

	// Too-big VarInt (5 continuation bytes).
	tooBig5 := []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01}
	r := NewReader(tooBig5)
	if _, err := r.VarInt(); !errors.Is(err, ErrVarIntTooBig) {
		t.Fatalf("Reader.VarInt(tooBig) = %v, want ErrVarIntTooBig", err)
	}
	if r.Remaining() != 1 {
		t.Fatalf("Reader.VarInt(tooBig) remaining = %d, want 1", r.Remaining())
	}
	if _, n, err := ReadVarInt(bytes.NewReader(tooBig5)); !errors.Is(err, ErrVarIntTooBig) || n != MaxVarIntLen {
		t.Fatalf("ReadVarInt(tooBig) = (_, %d, %v), want (%d, ErrVarIntTooBig)", n, err, MaxVarIntLen)
	}

	// Truncated VarInt at every length 0..4.
	for cut := 0; cut < 5; cut++ {
		tr := NewReader(tooBig5[:cut])
		if _, err := tr.VarInt(); !errors.Is(err, ErrShortBuffer) {
			t.Fatalf("Reader.VarInt(cut=%d) = %v, want ErrShortBuffer", cut, err)
		}
		if tr.Remaining() != 0 {
			t.Fatalf("Reader.VarInt(cut=%d) remaining = %d, want 0", cut, tr.Remaining())
		}
		if _, n, err := ReadVarInt(bytes.NewReader(tooBig5[:cut])); !errors.Is(err, io.EOF) || n != cut {
			t.Fatalf("ReadVarInt(cut=%d) = (_, %d, %v), want (%d, io.EOF)", cut, n, err, cut)
		}
	}

	varLongValues := []int64{
		0, 1, 127, 128, 16383, 16384, 1<<21 - 1, 1 << 21,
		1<<35 - 1, 1 << 35, math.MaxInt32, math.MaxInt64, -1, math.MinInt64,
	}
	for _, v := range varLongValues {
		got := AppendVarLong(nil, v)
		r := NewReader(got)
		rv, err := r.VarLong()
		if err != nil || rv != v || r.Remaining() != 0 {
			t.Fatalf("Reader.VarLong(%d) = (%d, %v, rem=%d)", v, rv, err, r.Remaining())
		}
		bv, n, err := ReadVarLong(bytes.NewReader(got))
		if err != nil || bv != v || n != len(got) {
			t.Fatalf("ReadVarLong(%d) = (%d, %d, %v)", v, bv, n, err)
		}
	}

	// Too-big VarLong (10 continuation bytes).
	tooBig10 := bytes.Repeat([]byte{0x80}, 11)
	r10 := NewReader(tooBig10)
	if _, err := r10.VarLong(); !errors.Is(err, ErrVarIntTooBig) || r10.Remaining() != 1 {
		t.Fatalf("Reader.VarLong(tooBig) err=%v rem=%d", ErrVarIntTooBig, r10.Remaining())
	}
	if _, n, err := ReadVarLong(bytes.NewReader(tooBig10)); !errors.Is(err, ErrVarIntTooBig) || n != MaxVarLongLen {
		t.Fatalf("ReadVarLong(tooBig) = (_, %d, %v)", n, err)
	}
}

func TestLPVec3EdgeCases(t *testing.T) {
	// Sub-epsilon, NaN, and negative zero encode to single 0x00 byte.
	for _, tc := range [][3]float64{
		{0, 0, 0},
		{-0.0, -0.0, -0.0},
		{math.NaN(), math.NaN(), math.NaN()},
		{1e-6, -1e-6, 0},
	} {
		w := NewWriter(8).LPVec3(tc[0], tc[1], tc[2])
		if !bytes.Equal(w.Bytes(), []byte{0x00}) {
			t.Fatalf("LPVec3(%v) = %x, want 00", tc, w.Bytes())
		}
	}

	// Infinity clamps to ±lpVec3MaxValue cleanly without panic.
	wInf := NewWriter(16).LPVec3(math.Inf(1), math.Inf(-1), math.NaN())
	rInf := NewReader(wInf.Bytes())
	x, y, z, err := rInf.LPVec3()
	if err != nil {
		t.Fatalf("LPVec3(Inf) decode: %v", err)
	}
	if x <= 0 || y >= 0 || math.Abs(z) > 1.0 {
		t.Fatalf("LPVec3(Inf) decoded = (%v, %v, %v)", x, y, z)
	}

	// Scale boundaries: 1, 2, 3 (no continuation), 4, 100, 10000 (with continuation).
	for _, v := range [][3]float64{
		{0.5, -0.5, 0.25},
		{1.5, -1.5, 1.0},
		{2.9, -2.1, 0.0},
		{3.0, -3.0, 3.0},
		{4.0, -4.0, 2.0},
		{100.25, -50.5, 75.75},
		{-10000.0, 5000.0, -2500.0},
	} {
		w := NewWriter(16).LPVec3(v[0], v[1], v[2])
		r := NewReader(w.Bytes())
		dx, dy, dz, err := r.LPVec3()
		if err != nil || r.Remaining() != 0 {
			t.Fatalf("LPVec3(%v) decode err=%v rem=%d", v, err, r.Remaining())
		}
		scale := math.Ceil(math.Max(math.Abs(v[0]), math.Max(math.Abs(v[1]), math.Abs(v[2]))))
		tol := scale / 16383.0 * 1.1
		if math.Abs(dx-v[0]) > tol || math.Abs(dy-v[1]) > tol || math.Abs(dz-v[2]) > tol {
			t.Fatalf("LPVec3(%v) got (%v,%v,%v) tol=%v", v, dx, dy, dz, tol)
		}
	}

	// Truncated LPVec3 buffers (both non-continuation and continuation).
	contBytes := NewWriter(16).LPVec3(5.0, 0, 0).Bytes()
	for cut := 0; cut < len(contBytes); cut++ {
		if _, _, _, err := NewReader(contBytes[:cut]).LPVec3(); !errors.Is(err, ErrShortBuffer) {
			t.Fatalf("LPVec3 truncated at %d/%d: err = %v, want ErrShortBuffer", cut, len(contBytes), err)
		}
	}
}

func TestReaderWriterStringEdgeCases(t *testing.T) {
	// Round-trip empty, ASCII, UTF-8, and max-length ASCII.
	for _, s := range []string{"", "hello", "café 😀 日本語", strings.Repeat("a", MaxStringLen)} {
		var w Writer
		w.String(s)
		r := NewReader(w.Bytes())
		got, err := r.String()
		if err != nil || got != s || r.Remaining() != 0 {
			t.Fatalf("String round-trip (len=%d): err=%v match=%v rem=%d", len(s), err, got == s, r.Remaining())
		}
	}

	// MaxStringLen multi-byte runes (> MaxStringLen bytes, <= MaxStringLen runes) must succeed.
	multiValid := strings.Repeat("é", MaxStringLen)
	var w Writer
	w.String(multiValid)
	if got, err := NewReader(w.Bytes()).String(); err != nil || got != multiValid {
		t.Fatalf("MaxStringLen 2-byte UTF-8: err=%v len=%d", err, len(got))
	}

	// MaxStringLen+1 ASCII runes -> ErrStringTooLong.
	var wTooLong Writer
	wTooLong.String(strings.Repeat("a", MaxStringLen+1))
	if _, err := NewReader(wTooLong.Bytes()).String(); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MaxStringLen+1 err = %v, want ErrStringTooLong", err)
	}

	// MaxStringLen+1 2-byte runes -> ErrStringTooLong.
	var wMultiTooLong Writer
	wMultiTooLong.String(strings.Repeat("é", MaxStringLen+1))
	if _, err := NewReader(wMultiTooLong.Bytes()).String(); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("MaxStringLen+1 2-byte err = %v, want ErrStringTooLong", err)
	}

	// Invalid UTF-8 -> ErrInvalidString.
	badUTF8 := AppendVarInt(nil, 2)
	badUTF8 = append(badUTF8, 0xFF, 0xFE)
	if _, err := NewReader(badUTF8).String(); !errors.Is(err, ErrInvalidString) {
		t.Fatalf("invalid UTF-8 err = %v, want ErrInvalidString", err)
	}

	// Negative string length -> ErrStringTooLong.
	negLen := AppendVarInt(nil, -1)
	if _, err := NewReader(negLen).String(); !errors.Is(err, ErrStringTooLong) {
		t.Fatalf("negative string length err = %v, want ErrStringTooLong", err)
	}
}

func TestPacketFramingLimitsAndMalformedInputs(t *testing.T) {
	// Threshold boundary tests: rawLen = threshold-1, threshold, threshold+1.
	const threshold = 64
	for _, bodyLen := range []int{0, 1, threshold - 2, threshold - 1, threshold, threshold + 1, 256, 70 * 1024} {
		body := bytes.Repeat([]byte("regionio"), bodyLen/8+1)[:bodyLen]
		for _, th := range []int32{-1, 0, threshold} {
			// Verify WritePacket and AppendPacket produce 100% identical bytes.
			appended, err := AppendPacketErr(nil, th, 0x25, body)
			if err != nil {
				t.Fatalf("AppendPacketErr(th=%d, len=%d): %v", th, bodyLen, err)
			}
			var written bytes.Buffer
			if err := WritePacket(&written, th, 0x25, body); err != nil {
				t.Fatalf("WritePacket(th=%d, len=%d): %v", th, bodyLen, err)
			}
			if !bytes.Equal(written.Bytes(), appended) {
				t.Fatalf("WritePacket != AppendPacket for th=%d len=%d", th, bodyLen)
			}

			pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(appended)), th)
			if err != nil {
				t.Fatalf("ReadPacket(th=%d, len=%d): %v", th, bodyLen, err)
			}
			if pkt.ID != 0x25 || !bytes.Equal(pkt.Data, body) {
				t.Fatalf("ReadPacket mismatch for th=%d len=%d: id=%d gotLen=%d", th, bodyLen, pkt.ID, len(pkt.Data))
			}
		}
	}

	// MaxPacketSize limits: frame length < 0 or > MaxPacketSize.
	for _, badLen := range []int32{-1, MaxPacketSize + 1} {
		raw := AppendVarInt(nil, badLen)
		if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(raw)), -1); !errors.Is(err, ErrPacketTooLarge) {
			t.Fatalf("ReadPacket(len=%d) = %v, want ErrPacketTooLarge", badLen, err)
		}
		if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(raw)), 256); !errors.Is(err, ErrPacketTooLarge) {
			t.Fatalf("ReadPacket compressed(len=%d) = %v, want ErrPacketTooLarge", badLen, err)
		}
	}

	// Compressed frame with dataLen < 0 or dataLen > MaxPacketSize.
	for _, badDataLen := range []int32{-1, MaxPacketSize + 1} {
		inner := AppendVarInt(nil, badDataLen)
		inner = append(inner, 0x78, 0x9c)
		frame := AppendVarInt(nil, int32(len(inner)))
		frame = append(frame, inner...)
		if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), 1); !errors.Is(err, ErrPacketTooLarge) {
			t.Fatalf("ReadPacket(dataLen=%d) = %v, want ErrPacketTooLarge", badDataLen, err)
		}
	}

	// Empty frame (length == 0).
	for _, th := range []int32{-1, 256} {
		if _, err := ReadPacket(bufio.NewReader(bytes.NewReader([]byte{0x00})), th); !errors.Is(err, ErrShortBuffer) {
			t.Fatalf("ReadPacket(empty frame, th=%d) = %v, want ErrShortBuffer", th, err)
		}
	}

	// Declared dataLen smaller than actual decompressed payload (extra decompressed byte).
	valid := AppendPacket(nil, 1, 3, []byte("hello world payload"))
	r := NewReader(valid)
	pktLen, _ := r.VarInt()
	inner := append([]byte(nil), valid[len(valid)-int(pktLen):]...)
	inner[0]-- // reduce declared dataLen by 1
	smaller := AppendVarInt(nil, int32(len(inner)))
	smaller = append(smaller, inner...)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(smaller)), 1); !errors.Is(err, ErrBadCompression) {
		t.Fatalf("ReadPacket(under-declared dataLen) = %v, want ErrBadCompression", err)
	}

	// Truncated zlib stream inside compressed packet.
	truncInner := inner[:len(inner)-3]
	truncInner[0]++ // restore original dataLen
	truncFrame := AppendVarInt(nil, int32(len(truncInner)))
	truncFrame = append(truncFrame, truncInner...)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(truncFrame)), 1); err == nil {
		t.Fatal("accepted truncated zlib stream")
	}
}

func TestPooledZlibStressRaceAndOversizedBuffers(t *testing.T) {
	// Include payloads below threshold, above threshold, and > maxPooledZlibBufCap (64KB).
	bodies := [][]byte{
		nil,
		[]byte("tiny"),
		bytes.Repeat([]byte("chunk-section-data-"), 256),
		bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04, 0xFE, 0xFF}, 16*1024), // 96KB (> 64KB pool cap)
	}
	badZlib := func() []byte {
		p := AppendVarInt(nil, 32)
		p = append(p, 0x78, 0x9c, 0xFF, 0xFF, 0x00, 0x00)
		f := AppendVarInt(nil, int32(len(p)))
		return append(f, p...)
	}()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			var buf bytes.Buffer
			for iter := 0; iter < 15; iter++ {
				body := bodies[(worker+iter)%len(bodies)]
				id := int32((worker+1)*10 + iter)

				buf.Reset()
				if err := WritePacket(&buf, 256, id, body); err != nil {
					t.Errorf("WritePacket: %v", err)
					return
				}
				pkt, err := ReadPacket(bufio.NewReader(&buf), 256)
				if err != nil {
					t.Errorf("ReadPacket: %v", err)
					return
				}
				if pkt.ID != id || !bytes.Equal(pkt.Data, body) {
					t.Errorf("round-trip mismatch worker=%d iter=%d", worker, iter)
					return
				}

				// Interleave an invalid zlib stream to ensure pool recovery under concurrency.
				if iter%5 == 0 {
					if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(badZlib)), 16); err == nil {
						t.Error("expected error for invalid zlib stream")
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkAppendVarInt(b *testing.B) {
	cases := []struct {
		name string
		v    int32
	}{
		{"1byte", 42},
		{"2byte", 1024},
		{"3byte", 25565},
		{"5byte_neg", -1},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var buf [8]byte
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = AppendVarInt(buf[:0], tc.v)
			}
		})
	}
}

func BenchmarkReaderVarInt(b *testing.B) {
	cases := []struct {
		name string
		v    int32
	}{
		{"1byte", 42},
		{"2byte", 1024},
		{"5byte_neg", -1},
	}
	for _, tc := range cases {
		raw := AppendVarInt(nil, tc.v)
		b.Run(tc.name, func(b *testing.B) {
			r := NewReader(raw)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r.pos = 0
				v, err := r.VarInt()
				if err != nil || v != tc.v {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkVarLongRoundTrip(b *testing.B) {
	var buf [16]byte
	const val int64 = 1234567890123
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc := AppendVarLong(buf[:0], val)
		r := Reader{buf: enc}
		got, err := r.VarLong()
		if err != nil || got != val {
			b.Fatal(err)
		}
	}
}

func BenchmarkLPVec3Write(b *testing.B) {
	w := NewWriter(16)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.buf = w.buf[:0]
		w.LPVec3(123.0/8000.0, -456.0/8000.0, 789.0/8000.0)
	}
}

func BenchmarkLPVec3Read(b *testing.B) {
	raw := NewWriter(16).LPVec3(123.0/8000.0, -456.0/8000.0, 789.0/8000.0).Bytes()
	r := NewReader(raw)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.pos = 0
		if _, _, _, err := r.LPVec3(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriterString(b *testing.B) {
	const s = "minecraft:overworld/region_chunk_update_packet"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var w Writer
		w.String(s)
		if w.Len() == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkReaderString(b *testing.B) {
	var w Writer
	w.String("minecraft:overworld/region_chunk_update_packet")
	raw := w.Bytes()
	r := NewReader(raw)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.pos = 0
		s, err := r.String()
		if err != nil || len(s) == 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkAppendPacketUncompressed(b *testing.B) {
	body := bytes.Repeat([]byte("position-update!"), 4)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame := AppendPacket(nil, -1, 0x1D, body)
		if len(frame) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkAppendPacketCompressed(b *testing.B) {
	smallBody := bytes.Repeat([]byte("move"), 16)
	largeBody := bytes.Repeat([]byte("chunk-palette-block-state-data-"), 128) // ~4KB

	b.Run("below_threshold", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			frame := AppendPacket(nil, 256, 0x1D, smallBody)
			if len(frame) == 0 {
				b.Fatal("empty")
			}
		}
	})
	b.Run("above_threshold_4KB", func(b *testing.B) {
		b.SetBytes(int64(len(largeBody)))
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			frame := AppendPacket(nil, 256, 0x2C, largeBody)
			if len(frame) == 0 {
				b.Fatal("empty")
			}
		}
	})
}

func BenchmarkWritePacket(b *testing.B) {
	smallBody := bytes.Repeat([]byte("move"), 16)
	largeBody := bytes.Repeat([]byte("chunk-palette-block-state-data-"), 128)

	b.Run("uncompressed_64B", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := WritePacket(io.Discard, -1, 0x1D, smallBody); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("compressed_below_threshold", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := WritePacket(io.Discard, 256, 0x1D, smallBody); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("compressed_above_threshold_4KB", func(b *testing.B) {
		b.SetBytes(int64(len(largeBody)))
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := WritePacket(io.Discard, 256, 0x2C, largeBody); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkReadPacket(b *testing.B) {
	smallBody := bytes.Repeat([]byte("move"), 16)
	largeBody := bytes.Repeat([]byte("chunk-palette-block-state-data-"), 128)

	uncompFrame := AppendPacket(nil, -1, 0x1D, smallBody)
	belowFrame := AppendPacket(nil, 256, 0x1D, smallBody)
	compFrame := AppendPacket(nil, 256, 0x2C, largeBody)

	b.Run("uncompressed_64B", func(b *testing.B) {
		var sr bytes.Reader
		br := bufio.NewReaderSize(&sr, 4096)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			sr.Reset(uncompFrame)
			br.Reset(&sr)
			pkt, err := ReadPacket(br, -1)
			if err != nil || pkt.ID != 0x1D {
				b.Fatal(err)
			}
		}
	})
	b.Run("compressed_below_threshold", func(b *testing.B) {
		var sr bytes.Reader
		br := bufio.NewReaderSize(&sr, 4096)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			sr.Reset(belowFrame)
			br.Reset(&sr)
			pkt, err := ReadPacket(br, 256)
			if err != nil || pkt.ID != 0x1D {
				b.Fatal(err)
			}
		}
	})
	b.Run("compressed_above_threshold_4KB", func(b *testing.B) {
		var sr bytes.Reader
		br := bufio.NewReaderSize(&sr, 4096)
		b.SetBytes(int64(len(largeBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			sr.Reset(compFrame)
			br.Reset(&sr)
			pkt, err := ReadPacket(br, 256)
			if err != nil || pkt.ID != 0x2C {
				b.Fatal(err)
			}
		}
	})
}
