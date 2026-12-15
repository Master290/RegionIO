package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"math"
	"testing"
	"unicode/utf8"
)

func FuzzReadPacketNeverPanics(f *testing.F) {
	f.Add(AppendPacket(nil, -1, 0, nil))
	f.Add(AppendPacket(nil, 1, 42, []byte("payload")))
	f.Fuzz(func(t *testing.T, input []byte) {
		_, _ = ReadPacket(bufio.NewReader(bytes.NewReader(input)), 256)
		_, _ = ReadPacket(bufio.NewReader(bytes.NewReader(input)), -1)
	})
}

func makeForgedCompressedFrame(declaredDataLen int32, realRaw []byte) []byte {
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(realRaw)
	_ = zw.Close()

	inner := AppendVarInt(nil, declaredDataLen)
	inner = append(inner, zbuf.Bytes()...)
	wire := AppendVarInt(nil, int32(len(inner)))
	return append(wire, inner...)
}

func FuzzReadPacketAllocBound(f *testing.F) {
	// Normal frames (uncompressed, below-threshold, compressed, chunked >16 KiB).
	f.Add([]byte{})
	f.Add([]byte{0x00})
	f.Add([]byte{0x80, 0x80, 0x80, 0x80, 0x80}) // VarInt too big
	f.Add(AppendPacket(nil, -1, 0x00, []byte("hello")))
	f.Add(AppendPacket(nil, 256, 0x01, []byte("small")))
	f.Add(AppendPacket(nil, 256, 0x2c, bytes.Repeat([]byte("chunk-"), 80)))
	f.Add(AppendPacket(nil, 256, 0x2c, bytes.Repeat([]byte("A"), 20*1024)))
	// Two concatenated frames.
	two := append(AppendPacket(nil, 16, 1, []byte("first-frame-payload-0123456789")),
		AppendPacket(nil, 16, 2, []byte("second"))...)
	f.Add(two)

	// DoS seeds: truncated 3-byte 2 MiB header, negative/oversized length, forged dataLen=2 MiB, zip-bomb.
	f.Add(AppendVarInt(nil, int32(MaxPacketSize)))
	f.Add(append(AppendVarInt(nil, int32(MaxPacketSize)), []byte("partial-bytes")...))
	f.Add(AppendVarInt(nil, int32(MaxPacketSize+1)))
	f.Add(AppendVarInt(nil, -1))
	f.Add(makeForgedCompressedFrame(int32(MaxPacketSize), append(AppendVarInt(nil, 7), []byte("short")...)))
	f.Add(makeForgedCompressedFrame(int32(32*1024), append(AppendVarInt(nil, 9), bytes.Repeat([]byte{'Z'}, 40*1024)...)))

	thresholds := []int32{-1, 0, 256}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 64*1024 {
			return
		}
		for _, threshold := range thresholds {
			br := bufio.NewReaderSize(bytes.NewReader(input), 1024)
			pkt, err := ReadPacket(br, threshold)
			if err != nil {
				continue
			}
			if len(pkt.Data) > MaxPacketSize {
				t.Fatalf("decoded packet body %d exceeds MaxPacketSize %d", len(pkt.Data), MaxPacketSize)
			}
			if threshold < 0 && len(pkt.Data) >= len(input) {
				t.Fatalf("uncompressed body len %d >= wire input len %d", len(pkt.Data), len(input))
			}
			// Round-trip invariant for valid decoded packets.
			reencoded, err := AppendPacketErr(nil, threshold, pkt.ID, pkt.Data)
			if err != nil {
				t.Fatalf("AppendPacketErr failed on decoded packet: %v", err)
			}
			rt, err := ReadPacket(bufio.NewReader(bytes.NewReader(reencoded)), threshold)
			if err != nil {
				t.Fatalf("round-trip ReadPacket failed (threshold=%d id=%d len=%d): %v", threshold, pkt.ID, len(pkt.Data), err)
			}
			if rt.ID != pkt.ID || !bytes.Equal(rt.Data, pkt.Data) {
				t.Fatalf("round-trip mismatch: got id=%d len=%d, want id=%d len=%d", rt.ID, len(rt.Data), pkt.ID, len(pkt.Data))
			}
		}
	})
}

func FuzzDecodeServerboundPackets(f *testing.F) {
	// Handshake seed
	hs := NewWriter(32).VarInt(ProtocolVersion).String("localhost").Uint16(25565).VarInt(NextStateLogin)
	f.Add(uint8(0), hs.Bytes())
	// Status Ping seed
	f.Add(uint8(1), NewWriter(8).Int64(123456789).Bytes())
	// LoginStart seed
	var sampleUUID [16]byte
	sampleUUID[0] = 0x42
	f.Add(uint8(2), NewWriter(32).String("Steve").UUID(sampleUUID).Bytes())
	// ConfigClientInformation seed
	f.Add(uint8(3), NewWriter(32).String("en_us").Byte(8).VarInt(0).Bool(true).Byte(0x7f).VarInt(1).Bool(false).Bool(true).VarInt(0).Bytes())
	// ConfigKnownPacks seed
	f.Add(uint8(4), NewWriter(32).VarInt(1).String("minecraft").String("core").String(GameVersion).Bytes())
	// PlayMovePosRot seed
	f.Add(uint8(5), NewWriter(40).Float64(1.5).Float64(64.0).Float64(-3.25).Float32(90.0).Float32(-15.0).Byte(1).Bytes())
	// PlayPlayerAction / Position seed
	f.Add(uint8(6), NewWriter(24).VarInt(0).Position(-1024, 64, 2048).Byte(1).VarInt(7).Bytes())
	// LPVec3 seeds (zero, small, continuation scale)
	f.Add(uint8(7), NewWriter(16).LPVec3(0, 0, 0).Bytes())
	f.Add(uint8(7), NewWriter(16).LPVec3(1.25, -0.5, 2.75).Bytes())
	f.Add(uint8(7), NewWriter(16).LPVec3(1000.5, -512.25, 9999.0).Bytes())
	// Malformed / boundary seeds
	f.Add(uint8(8), []byte{})
	f.Add(uint8(8), AppendVarInt(nil, int32(MaxStringLen*3+1)))
	f.Add(uint8(8), append(AppendVarInt(nil, 4), 0xff, 0xfe, 0xfd, 0xfc)) // invalid UTF-8
	f.Add(uint8(9), []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, mode uint8, payload []byte) {
		if len(payload) > 64*1024 {
			return
		}
		r := NewReader(payload)
		switch mode % 10 {
		case 0: // Handshake layout
			if v, err := r.VarInt(); err == nil {
				rt, _, err2 := ReadVarInt(bytes.NewReader(AppendVarInt(nil, v)))
				if err2 != nil || rt != v {
					t.Fatalf("VarInt round-trip mismatch: %d -> %d (%v)", v, rt, err2)
				}
			}
			if s, err := r.String(); err == nil {
				checkProtocolStringInvariants(t, s)
			}
			_, _ = r.Uint16()
			_, _ = r.VarInt()
		case 1: // Ping / VarLong layout
			_, _ = r.Int64()
			if vl, err := r.VarLong(); err == nil {
				rt, _, err2 := ReadVarLong(bytes.NewReader(AppendVarLong(nil, vl)))
				if err2 != nil || rt != vl {
					t.Fatalf("VarLong round-trip mismatch: %d -> %d (%v)", vl, rt, err2)
				}
			}
		case 2: // LoginStart layout
			if s, err := r.String(); err == nil {
				checkProtocolStringInvariants(t, s)
			}
			_, _ = r.UUID()
		case 3: // ClientInformation layout
			if s, err := r.String(); err == nil {
				checkProtocolStringInvariants(t, s)
			}
			_, _ = r.ReadByte()
			_, _ = r.VarInt()
			_, _ = r.Bool()
			_, _ = r.ReadByte()
			_, _ = r.VarInt()
			_, _ = r.Bool()
			_, _ = r.Bool()
			_, _ = r.VarInt()
		case 4: // KnownPacks layout (bounded count)
			n, err := r.VarInt()
			if err == nil && n >= 0 && n <= 64 {
				for i := int32(0); i < n; i++ {
					for j := 0; j < 3; j++ {
						s, err := r.String()
						if err != nil {
							break
						}
						checkProtocolStringInvariants(t, s)
					}
				}
			}
		case 5: // PlayMovePosRot layout
			_, _ = r.Float64()
			_, _ = r.Float64()
			_, _ = r.Float64()
			_, _ = r.Float32()
			_, _ = r.Float32()
			_, _ = r.ReadByte()
		case 6: // PlayPlayerAction + Position round-trip
			_, _ = r.VarInt()
			if x, y, z, err := r.Position(); err == nil {
				w := NewWriter(8).Position(x, y, z)
				rx, ry, rz, err2 := NewReader(w.Bytes()).Position()
				if err2 != nil || rx != x || ry != y || rz != z {
					t.Fatalf("Position round-trip (%d,%d,%d) -> (%d,%d,%d) err=%v", x, y, z, rx, ry, rz, err2)
				}
			}
			_, _ = r.ReadByte()
			_, _ = r.VarInt()
		case 7: // LPVec3 decode & re-encode safety
			if x, y, z, err := r.LPVec3(); err == nil {
				if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) ||
					math.IsInf(x, 0) || math.IsInf(y, 0) || math.IsInf(z, 0) {
					t.Fatalf("LPVec3 produced non-finite vector: (%v, %v, %v)", x, y, z)
				}
				w := NewWriter(16).LPVec3(x, y, z)
				_, _, _, err2 := NewReader(w.Bytes()).LPVec3()
				if err2 != nil {
					t.Fatalf("LPVec3 re-encoded decode failed: %v", err2)
				}
			}
		case 8: // String + raw cursor stress
			for i := 0; i < 8 && r.Remaining() > 0; i++ {
				s, err := r.String()
				if err != nil {
					break
				}
				checkProtocolStringInvariants(t, s)
			}
		default: // VarInt / VarLong stream stress
			for i := 0; i < 16 && r.Remaining() > 0; i++ {
				if _, err := r.VarInt(); err != nil {
					break
				}
			}
			r2 := NewReader(payload)
			for i := 0; i < 16 && r2.Remaining() > 0; i++ {
				if _, err := r2.VarLong(); err != nil {
					break
				}
			}
		}
		if r.Remaining() < 0 {
			t.Fatalf("negative remaining bytes: %d", r.Remaining())
		}
	})
}

func checkProtocolStringInvariants(t *testing.T, s string) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("Reader.String returned invalid UTF-8: %x", []byte(s))
	}
	if utf8.RuneCountInString(s) > MaxStringLen {
		t.Fatalf("Reader.String rune count %d exceeds MaxStringLen %d", utf8.RuneCountInString(s), MaxStringLen)
	}
}
