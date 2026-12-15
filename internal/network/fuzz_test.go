package network

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"strings"
	"testing"

	"regionio/internal/protocol"
)

type fuzzTrickleReader struct {
	data []byte
	pos  int
	step int
}

func (r *fuzzTrickleReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := r.step
	if n <= 0 || n > len(p) {
		n = len(p)
	}
	if rem := len(r.data) - r.pos; n > rem {
		n = rem
	}
	copy(p, r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

func makeFuzzForgedCompressed(declaredLen int32, realRaw []byte) []byte {
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(realRaw)
	_ = zw.Close()

	inner := protocol.AppendVarInt(nil, declaredLen)
	inner = append(inner, zbuf.Bytes()...)
	wire := protocol.AppendVarInt(nil, int32(len(inner)))
	return append(wire, inner...)
}

func FuzzConnReadPacketFast(f *testing.F) {
	// Valid single and multi-frame streams across states & compression thresholds.
	f.Add(uint8(0), uint8(0), protocol.AppendPacket(nil, -1, protocol.HandshakeID, []byte("hs")))
	f.Add(uint8(2), uint8(1), protocol.AppendPacket(nil, 256, protocol.LoginStartID, []byte("Alice")))
	f.Add(uint8(4), uint8(3), protocol.AppendPacket(nil, 256, 0x2c, bytes.Repeat([]byte("chunk-data-"), 64)))
	f.Add(uint8(4), uint8(3), protocol.AppendPacket(nil, 256, 0x2c, bytes.Repeat([]byte{'A'}, 20*1024)))
	multi := append(
		protocol.AppendPacket(nil, 16, 0x05, bytes.Repeat([]byte("frame1-"), 10)),
		protocol.AppendPacket(nil, 16, 0x06, bytes.Repeat([]byte("frame2-"), 10))...,
	)
	f.Add(uint8(4), uint8(2), multi)

	// DoS & corruption seeds: truncated 2M header, phase cap overflow, forged dataLen, zip-bomb, corrupt Adler-32.
	f.Add(uint8(4), uint8(0), protocol.AppendVarInt(nil, int32(protocol.MaxPacketSize)))
	f.Add(uint8(0), uint8(0), protocol.AppendVarInt(nil, int32(maxHandshakeStatusPacketSize+1)))
	f.Add(uint8(2), uint8(0), protocol.AppendVarInt(nil, int32(maxLoginPacketSize+1)))
	f.Add(uint8(3), uint8(0), protocol.AppendVarInt(nil, int32(maxConfigPacketSize+1)))
	f.Add(uint8(4), uint8(3), makeFuzzForgedCompressed(int32(protocol.MaxPacketSize), append(protocol.AppendVarInt(nil, 1), []byte("short")...)))
	f.Add(uint8(4), uint8(3), makeFuzzForgedCompressed(int32(32*1024), append(protocol.AppendVarInt(nil, 2), bytes.Repeat([]byte{'Z'}, 40*1024)...)))
	badAdler := protocol.AppendPacket(nil, 16, 0x05, bytes.Repeat([]byte("adler-check-"), 8))
	badAdler[len(badAdler)-1] ^= 0xff
	f.Add(uint8(4), uint8(2), badAdler)
	f.Add(uint8(4), uint8(0), []byte{0x00})

	states := []protocol.State{
		protocol.StateHandshaking,
		protocol.StateStatus,
		protocol.StateLogin,
		protocol.StateConfiguration,
		protocol.StatePlay,
	}
	thresholds := []int32{-1, 0, 16, 256}

	f.Fuzz(func(t *testing.T, stateIdx uint8, threshIdx uint8, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		state := states[int(stateIdx)%len(states)]
		threshold := thresholds[int(threshIdx)%len(thresholds)]
		maxSize := maxPacketSizeForState(state)

		// Reuse a lightweight Conn (without spawning writeLoop) across up to 4 frames
		// to exercise flate.Resetter, readBuf, Peek, and chunked streaming paths.
		c := &Conn{
			br:                   bufio.NewReaderSize(bytes.NewReader(data), 4096),
			state:                state,
			compressionThreshold: threshold,
		}
		for i := 0; i < 4; i++ {
			pkt, err := c.readPacketFast(threshold)
			if err != nil {
				break
			}
			if len(pkt.Data) > maxSize {
				t.Fatalf("state=%v decoded len %d exceeds phase cap %d", state, len(pkt.Data), maxSize)
			}
		}

		// Also exercise slow/trickle reads (bypasses Peek fast path) on small inputs.
		if len(data) <= 4096 {
			tr := &fuzzTrickleReader{data: data, step: 3}
			c.br.Reset(tr)
			for i := 0; i < 4; i++ {
				pkt, err := c.readPacketFast(threshold)
				if err != nil {
					break
				}
				if len(pkt.Data) > maxSize {
					t.Fatalf("trickle state=%v decoded len %d exceeds phase cap %d", state, len(pkt.Data), maxSize)
				}
			}
		}
	})
}

func FuzzRCONAndQueryDecode(f *testing.F) {
	// RCON valid & malformed seeds.
	f.Add([]byte{})
	f.Add([]byte{0x01, 0x02, 0x03})
	f.Add(EncodeRCONPacket(RCONPacket{RequestID: 1, Type: RCONTypeAuth, Payload: "secret"}))
	f.Add(EncodeRCONPacket(RCONPacket{RequestID: 2, Type: RCONTypeExecCommand, Payload: "list"}))
	f.Add(EncodeRCONPacket(RCONPacket{RequestID: 3, Type: RCONTypeResponseValue, Payload: "ok"}))
	// RCON DoS/boundary seeds: length < 10, length > max, negative length, missing NUL padding.
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], 9)
	f.Add(append([]byte(nil), lenBuf[:]...))
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(RCONMaxFrameLength+1))
	f.Add(append([]byte(nil), lenBuf[:]...))
	binary.LittleEndian.PutUint32(lenBuf[:], 0xffffffff)
	f.Add(append([]byte(nil), lenBuf[:]...))
	badPad := EncodeRCONPacket(RCONPacket{RequestID: 1, Type: RCONTypeAuth, Payload: "pw"})
	badPad[len(badPad)-1] = 0x01
	f.Add(badPad)

	// GS4 Query valid & malformed seeds.
	f.Add(EncodeQueryHandshakeRequest(0x01020304))
	f.Add(EncodeQueryStatRequest(0x01020304, 123456, false))
	f.Add(EncodeQueryStatRequest(0x01020304, 123456, true))
	f.Add([]byte{QueryMagicByte0, QueryMagicByte1, 0x7f, 0, 0, 0, 1})
	f.Add([]byte{QueryTypeHandshake, 0, 0, 0, 1, '1', '2', '3', 0})
	f.Add([]byte{QueryTypeStat, 0, 0, 0, 1, 'M', 'O', 'T', 'D', 0, 'S', 'M', 'P', 0, 'w', 0, '0', 0, '2', '0', 0, 0xdd, 0x63, '0', 0})

	qs := NewQueryServer(nil, nil)
	qs.maxChallenges = 32

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 16*1024 {
			return
		}

		// 1. RCON decode (strict incoming limit and response limit) + round-trip.
		if pkt, err := decodeRCONPacket(bytes.NewReader(data), RCONMaxFrameLength); err == nil {
			re := EncodeRCONPacket(pkt)
			rt, err2 := DecodeRCONPacket(bytes.NewReader(re))
			if err2 != nil || rt != pkt {
				t.Fatalf("RCON round-trip mismatch: got (%+v, %v), want %+v", rt, err2, pkt)
			}
		}
		_, _ = DecodeRCONPacket(bytes.NewReader(data))

		// 2. GS4 Query server handler and response decoders.
		_, _ = qs.HandleQueryPacket("192.0.2.1:12345", data)
		_, _, _ = DecodeQueryHandshakeResponse(data)
		_, _ = DecodeBasicStatResponse(data)
		_, _ = DecodeFullStatResponse(data)
	})
}

func FuzzParseCommandLine(f *testing.F) {
	seeds := []string{
		"",
		"   \t\n  ",
		"/",
		"list",
		"/say hello world",
		`/give @p minecraft:diamond_sword[enchantments={"minecraft:sharpness":5},custom_name='{"text":"Blade \\"X\\""}'] 1`,
		`/execute as @e[type=minecraft:zombie,distance=..10,nbt={Tags:["a","b"]}] at @s run tp ~ ~1 ~`,
		`/tellraw @a {"text":"unclosed`,
		`/data merge entity @s {CustomName:'unclosed single`,
		`/say trailing backslash \`,
		strings.Repeat("[", 256) + strings.Repeat("]", 256),
		strings.Repeat("{", 256) + strings.Repeat("}", 256),
		strings.Repeat(`"`, 129),
		strings.Repeat(`'`, 129),
		"/Say\x00NullByte\xff\xfe",
		"/tp @a[x=1,y=2,z=3,dx=4,dy=5,dz=6,limit=1,sort=nearest] 0 64 0",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, line string) {
		if len(line) > 16*1024 {
			return
		}
		parsed, err := ParseCommandLine(line)
		if err != nil {
			return
		}
		if parsed.Name == "" {
			t.Fatalf("ParseCommandLine(%q) returned nil error with empty Name", line)
		}
		if parsed.Name != strings.ToLower(parsed.Name) {
			t.Fatalf("ParseCommandLine(%q) Name = %q is not lowercased", line, parsed.Name)
		}
	})
}
