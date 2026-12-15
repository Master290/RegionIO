package network

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"net"
	"runtime"
	"testing"
	"time"

	"regionio/internal/protocol"
)

type bytesReadConn struct {
	r *bytes.Reader
}

func (c *bytesReadConn) Read(p []byte) (int, error)         { return c.r.Read(p) }
func (c *bytesReadConn) Write(p []byte) (int, error)        { return len(p), nil }
func (c *bytesReadConn) Close() error                       { return nil }
func (c *bytesReadConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 25565} }
func (c *bytesReadConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 54321} }
func (c *bytesReadConn) SetDeadline(time.Time) error        { return nil }
func (c *bytesReadConn) SetReadDeadline(time.Time) error    { return nil }
func (c *bytesReadConn) SetWriteDeadline(time.Time) error   { return nil }

func measureConnAllocBytes(fn func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	if after.TotalAlloc < before.TotalAlloc {
		return 0
	}
	return after.TotalAlloc - before.TotalAlloc
}

func TestConnPhaseFrameCaps(t *testing.T) {
	cases := []struct {
		name    string
		state   protocol.State
		maxSize int
	}{
		{"handshaking", protocol.StateHandshaking, maxHandshakeStatusPacketSize},
		{"status", protocol.StateStatus, maxHandshakeStatusPacketSize},
		{"login", protocol.StateLogin, maxLoginPacketSize},
		{"configuration", protocol.StateConfiguration, maxConfigPacketSize},
		{"play", protocol.StatePlay, protocol.MaxPacketSize},
	}

	for _, tc := range cases {
		t.Run(tc.name+"_wire_length_cap", func(t *testing.T) {
			// Exact cap + 1 must fail with ErrPacketTooLarge immediately from header alone.
			overWire := protocol.AppendVarInt(nil, int32(tc.maxSize+1))
			c := NewConn(&bytesReadConn{r: bytes.NewReader(overWire)})
			defer c.Close()
			c.SetState(tc.state)
			if _, err := c.ReadPacket(); !errors.Is(err, protocol.ErrPacketTooLarge) {
				t.Fatalf("state=%v len=%d err = %v, want ErrPacketTooLarge", tc.state, tc.maxSize+1, err)
			}

			// Exact cap (for non-Play states; Play uses 300 KiB to keep test fast) must succeed.
			okBodyLen := tc.maxSize - 1 // 1-byte packet ID (0x01) + body = maxSize
			if tc.state == protocol.StatePlay {
				okBodyLen = maxConfigPacketSize + 1024
			}
			okFrame := protocol.AppendPacket(nil, -1, 1, bytes.Repeat([]byte{'x'}, okBodyLen))
			cOK := NewConn(&bytesReadConn{r: bytes.NewReader(okFrame)})
			defer cOK.Close()
			cOK.SetState(tc.state)
			pkt, err := cOK.ReadPacket()
			if err != nil {
				t.Fatalf("state=%v valid frame len=%d failed: %v", tc.state, len(okFrame), err)
			}
			if pkt.ID != 1 || len(pkt.Data) != okBodyLen {
				t.Fatalf("state=%v decoded id=%d len=%d, want 1 / %d", tc.state, pkt.ID, len(pkt.Data), okBodyLen)
			}
		})

		t.Run(tc.name+"_compressed_dataLen_cap", func(t *testing.T) {
			// Tiny compressed frame whose declared uncompressed dataLen exceeds phase cap.
			var zbuf bytes.Buffer
			zw := zlib.NewWriter(&zbuf)
			_, _ = zw.Write([]byte{0x01, 'a', 'b'})
			_ = zw.Close()

			inner := protocol.AppendVarInt(nil, int32(tc.maxSize+1))
			inner = append(inner, zbuf.Bytes()...)
			wire := protocol.AppendVarInt(nil, int32(len(inner)))
			wire = append(wire, inner...)

			c := NewConn(&bytesReadConn{r: bytes.NewReader(wire)})
			defer c.Close()
			c.SetState(tc.state)
			c.EnableCompression(256)
			if _, err := c.ReadPacket(); !errors.Is(err, protocol.ErrPacketTooLarge) {
				t.Fatalf("state=%v dataLen=%d err = %v, want ErrPacketTooLarge", tc.state, tc.maxSize+1, err)
			}
		})
	}
}

func TestConnStreamingDecompressionLargeValidAndCorrupt(t *testing.T) {
	body := make([]byte, 100*1024+19)
	for i := range body {
		body[i] = byte((i*17 + 3) & 0xff)
	}
	wire := protocol.AppendPacket(nil, 256, 0x2c, body)

	// 1. Valid large compressed packet decodes byte-identically.
	c := NewConn(&bytesReadConn{r: bytes.NewReader(wire)})
	defer c.Close()
	c.SetState(protocol.StatePlay)
	c.EnableCompression(256)
	pkt, err := c.ReadPacket()
	if err != nil {
		t.Fatalf("ReadPacket valid 100 KiB compressed: %v", err)
	}
	if pkt.ID != 0x2c || !bytes.Equal(pkt.Data, body) {
		t.Fatalf("decoded mismatch: id=%#x len=%d", pkt.ID, len(pkt.Data))
	}

	// 2. Flipping a byte in the Adler-32 trailer must fail with ErrBadCompression.
	badAdler := append([]byte(nil), wire...)
	badAdler[len(badAdler)-1] ^= 0xff
	cBad := NewConn(&bytesReadConn{r: bytes.NewReader(badAdler)})
	defer cBad.Close()
	cBad.SetState(protocol.StatePlay)
	cBad.EnableCompression(256)
	if _, err := cBad.ReadPacket(); !errors.Is(err, protocol.ErrBadCompression) {
		t.Fatalf("corrupt Adler-32 err = %v, want ErrBadCompression", err)
	}

	// 3. Deflate stream expanding beyond declared dataLen (>16 KiB) must fail with ErrBadCompression.
	realRaw := protocol.AppendVarInt(nil, 0x05)
	realRaw = append(realRaw, bytes.Repeat([]byte{'Z'}, 40*1024)...)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(realRaw)
	_ = zw.Close()

	inner := protocol.AppendVarInt(nil, int32(32*1024))
	inner = append(inner, zbuf.Bytes()...)
	bombWire := protocol.AppendVarInt(nil, int32(len(inner)))
	bombWire = append(bombWire, inner...)

	cBomb := NewConn(&bytesReadConn{r: bytes.NewReader(bombWire)})
	defer cBomb.Close()
	cBomb.SetState(protocol.StatePlay)
	cBomb.EnableCompression(256)
	if _, err := cBomb.ReadPacket(); !errors.Is(err, protocol.ErrBadCompression) {
		t.Fatalf("oversized deflate stream err = %v, want ErrBadCompression", err)
	}
}

func TestConnDoSAllocationsBounded(t *testing.T) {
	t.Run("uncompressed_3byte_2MiB_header_eof", func(t *testing.T) {
		wire := protocol.AppendVarInt(nil, int32(protocol.MaxPacketSize))
		c := NewConn(&bytesReadConn{r: bytes.NewReader(wire)})
		defer c.Close()
		c.SetState(protocol.StatePlay)

		var err error
		allocs := measureConnAllocBytes(func() {
			_, err = c.ReadPacket()
		})
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v, want EOF/UnexpectedEOF", err)
		}
		if allocs >= 128*1024 {
			t.Fatalf("truncated 2 MiB frame allocated %d bytes (want < 128 KiB)", allocs)
		}
	})

	t.Run("compressed_forged_2MiB_dataLen", func(t *testing.T) {
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(protocol.AppendVarInt(nil, 0x05))
		_, _ = zw.Write([]byte("tiny-real-payload"))
		_ = zw.Close()

		inner := protocol.AppendVarInt(nil, int32(protocol.MaxPacketSize))
		inner = append(inner, zbuf.Bytes()...)
		wire := protocol.AppendVarInt(nil, int32(len(inner)))
		wire = append(wire, inner...)

		// Warm flate.Reader on c before measuring so one-time reader init is excluded.
		warm := protocol.AppendPacket(nil, 4, 1, []byte("warm-flate-reader"))
		combined := append(warm, wire...)
		c := NewConn(&bytesReadConn{r: bytes.NewReader(combined)})
		defer c.Close()
		c.SetState(protocol.StatePlay)
		c.EnableCompression(4)
		if _, err := c.ReadPacket(); err != nil {
			t.Fatalf("warm ReadPacket: %v", err)
		}

		var err error
		allocs := measureConnAllocBytes(func() {
			_, err = c.ReadPacket()
		})
		if err == nil {
			t.Fatal("expected forged 2 MiB dataLen compressed frame to fail")
		}
		if allocs >= 128*1024 {
			t.Fatalf("forged compressed dataLen=2 MiB allocated %d bytes (want < 128 KiB)", allocs)
		}
	})
}
