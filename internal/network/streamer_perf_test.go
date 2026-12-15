package network

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"errors"
	"hash/adler32"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

type discardNetConn struct{}

func (discardNetConn) Read([]byte) (int, error)         { return 0, net.ErrClosed }
func (discardNetConn) Write(p []byte) (int, error)      { return len(p), nil }
func (discardNetConn) Close() error                     { return nil }
func (discardNetConn) LocalAddr() net.Addr              { return testAddr("local") }
func (discardNetConn) RemoteAddr() net.Addr             { return testAddr("remote") }
func (discardNetConn) SetDeadline(time.Time) error      { return nil }
func (discardNetConn) SetReadDeadline(time.Time) error  { return nil }
func (discardNetConn) SetWriteDeadline(time.Time) error { return nil }

// loopingReaderConn serves a repeating pre-built wire stream with zero allocations.
type loopingReaderConn struct {
	data []byte
	off  int
}

func (c *loopingReaderConn) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, net.ErrClosed
	}
	n := 0
	for n < len(p) {
		copied := copy(p[n:], c.data[c.off:])
		n += copied
		c.off += copied
		if c.off >= len(c.data) {
			c.off = 0
		}
	}
	return n, nil
}
func (c *loopingReaderConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *loopingReaderConn) Close() error                     { return nil }
func (c *loopingReaderConn) LocalAddr() net.Addr              { return testAddr("local") }
func (c *loopingReaderConn) RemoteAddr() net.Addr             { return testAddr("remote") }
func (c *loopingReaderConn) SetDeadline(time.Time) error      { return nil }
func (c *loopingReaderConn) SetReadDeadline(time.Time) error  { return nil }
func (c *loopingReaderConn) SetWriteDeadline(time.Time) error { return nil }

func newTCPConnPair(tb testing.TB) (*Conn, *Conn) {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen tcp: %v", err)
	}
	defer ln.Close()

	acceptCh := make(chan net.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		c, aerr := ln.Accept()
		if aerr != nil {
			errCh <- aerr
			return
		}
		acceptCh <- c
	}()

	clientRaw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		tb.Fatalf("dial tcp: %v", err)
	}
	if tc, ok := clientRaw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	var serverRaw net.Conn
	select {
	case serverRaw = <-acceptCh:
	case aerr := <-errCh:
		_ = clientRaw.Close()
		tb.Fatalf("accept tcp: %v", aerr)
	}
	if tc, ok := serverRaw.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return NewConn(serverRaw), NewConn(clientRaw)
}

func makeBenchmarkPayload(size int) []byte {
	// Realistic chunk-like compressible payload (mix of runs and structured bytes).
	buf := make([]byte, size)
	for i := range buf {
		if (i/16)%3 == 0 {
			buf[i] = byte((i / 64) & 0x0f)
		} else {
			buf[i] = byte((i*13 + i/7) & 0x3f)
		}
	}
	return buf
}

func BenchmarkStreamerInitialRadius(b *testing.B) {
	const viewRadius = 8
	cache := world.NewCache(256, func(cx, cz int32) *world.Chunk {
		return world.NewChunk(cx, cz, world.BiomePlains)
	})
	if err := cache.Pregenerate(context.Background(), 0, 0, viewRadius+1); err != nil {
		b.Fatal(err)
	}
	conn := NewConn(discardNetConn{})
	conn.EnableCompression(256)
	defer conn.Close()

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := newStreamer(cache, conn, nil, viewRadius)
		s.poolSize = 8
		if _, superseded := s.processRecenter(ctx, 0, 0); superseded {
			b.Fatal("unexpected supersession")
		}
		s.tickets.Close()
	}
}

func BenchmarkStreamerMoveCenter(b *testing.B) {
	const viewRadius = 8
	cache := world.NewCache(256, func(cx, cz int32) *world.Chunk {
		return world.NewChunk(cx, cz, world.BiomePlains)
	})
	if err := cache.Pregenerate(context.Background(), 0, 0, viewRadius+2); err != nil {
		b.Fatal(err)
	}
	conn := NewConn(discardNetConn{})
	conn.EnableCompression(256)
	defer conn.Close()

	s := newStreamer(cache, conn, nil, viewRadius)
	s.poolSize = 8
	defer s.tickets.Close()
	ctx := context.Background()
	if _, superseded := s.processRecenter(ctx, 0, 0); superseded {
		b.Fatal("unexpected initial supersession")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cx := int32(i & 1) // alternate between (0,0) and (1,0)
		if _, superseded := s.processRecenter(ctx, cx, 0); superseded {
			b.Fatal("unexpected supersession")
		}
	}
}

func BenchmarkConnWritePacketRaw(b *testing.B) {
	conn := NewConn(discardNetConn{})
	defer conn.Close()
	payload := makeBenchmarkPayload(128)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := conn.Send(protocol.PlayMoveEntityPosRot, payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkConnWritePacketCompressed(b *testing.B) {
	conn := NewConn(discardNetConn{})
	conn.EnableCompression(256)
	defer conn.Close()
	payload := makeBenchmarkPayload(4096)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := conn.Send(protocol.PlayLevelChunk, payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkConnReadPacketCompressed(b *testing.B) {
	payload := makeBenchmarkPayload(4096)
	frame := protocol.AppendPacket(nil, 256, protocol.PlayLevelChunk, payload)
	// Repeat multiple frames so the reader sees a steady stream.
	stream := bytes.Repeat(frame, 64)
	raw := &loopingReaderConn{data: stream}
	conn := NewConn(raw)
	conn.SetState(protocol.StatePlay)
	conn.EnableCompression(256)
	defer conn.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pkt, err := conn.ReadPacket()
		if err != nil {
			b.Fatal(err)
		}
		if pkt.ID != protocol.PlayLevelChunk {
			b.Fatalf("unexpected packet ID %d", pkt.ID)
		}
	}
}

func BenchmarkConnRoundTripBatch(b *testing.B) {
	serverConn, clientConn := newTCPConnPair(b)
	defer serverConn.Close()
	defer clientConn.Close()

	const threshold = 256
	serverConn.EnableCompression(threshold)
	clientConn.EnableCompression(threshold)

	const batchSize = 8
	chunkPayload := makeBenchmarkPayload(4096)
	chunkFrame := protocol.AppendPacket(nil, threshold, protocol.PlayLevelChunk, chunkPayload)
	smallPayload := makeBenchmarkPayload(64)

	errCh := make(chan error, 1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		go func() {
			if err := serverConn.Send(protocol.PlayChunkBatchStart, nil); err != nil {
				errCh <- err
				return
			}
			for j := 0; j < batchSize; j++ {
				if err := serverConn.SendFramed(chunkFrame); err != nil {
					errCh <- err
					return
				}
			}
			if err := serverConn.Send(protocol.PlayMoveEntityPosRot, smallPayload); err != nil {
				errCh <- err
				return
			}
			w := protocol.NewWriter(5)
			w.VarInt(batchSize)
			errCh <- serverConn.SendWriter(protocol.PlayChunkBatchFinished, w)
		}()

		const totalPackets = batchSize + 3
		for j := 0; j < totalPackets; j++ {
			if _, err := clientConn.ReadPacket(); err != nil {
				b.Fatalf("client ReadPacket[%d]: %v", j, err)
			}
		}
		if err := <-errCh; err != nil {
			b.Fatalf("server batch send: %v", err)
		}
	}
}

// trickleReaderConn delivers at most maxChunk bytes per Read to exercise
// non-buffered ReadPacket paths (c.readBuf and multi-read VarInt/payload).
type trickleReaderConn struct {
	data     []byte
	off      int
	maxChunk int
}

func (c *trickleReaderConn) Read(p []byte) (int, error) {
	if c.off >= len(c.data) {
		return 0, io.EOF
	}
	n := len(p)
	if c.maxChunk > 0 && n > c.maxChunk {
		n = c.maxChunk
	}
	rem := len(c.data) - c.off
	if n > rem {
		n = rem
	}
	copy(p[:n], c.data[c.off:c.off+n])
	c.off += n
	return n, nil
}
func (c *trickleReaderConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *trickleReaderConn) Close() error                     { return nil }
func (c *trickleReaderConn) LocalAddr() net.Addr              { return testAddr("local") }
func (c *trickleReaderConn) RemoteAddr() net.Addr             { return testAddr("remote") }
func (c *trickleReaderConn) SetDeadline(time.Time) error      { return nil }
func (c *trickleReaderConn) SetReadDeadline(time.Time) error  { return nil }
func (c *trickleReaderConn) SetWriteDeadline(time.Time) error { return nil }

func TestConnFramingWireExactness(t *testing.T) {
	thresholds := []int32{-1, 0, 1, 16, 256}
	ids := []int32{0x00, 0x0c, 0x2c, 0x7f, 0x80, 0x3fff, 0x4000, 0x1fffff}
	sizes := []int{0, 1, 14, 15, 16, 17, 254, 255, 256, 257, 1024, 4096, maxPooledFrameCap + 4096}

	for _, threshold := range thresholds {
		var wantStream bytes.Buffer
		raw := &recordingConn{}
		conn := NewConn(raw)
		if threshold >= 0 {
			conn.EnableCompression(threshold)
		}

		type sentCase struct {
			id   int32
			body []byte
		}
		var sent []sentCase

		for i, id := range ids {
			for j, sz := range sizes {
				// Keep oversized test count compact while still exercising every ID/size combo.
				if sz > 4096 && i > 1 {
					continue
				}
				var body []byte
				if sz > 0 {
					body = makeBenchmarkPayload(sz)
					body[0] = byte(i*17 + j)
				}
				want := protocol.AppendPacket(nil, threshold, id, body)
				wantStream.Write(want)
				if (i+j)%2 == 0 {
					if err := conn.Send(id, body); err != nil {
						t.Fatalf("Send(th=%d, id=%#x, sz=%d): %v", threshold, id, sz, err)
					}
				} else {
					if err := conn.Enqueue(id, body); err != nil {
						t.Fatalf("Enqueue(th=%d, id=%#x, sz=%d): %v", threshold, id, sz, err)
					}
				}
				sent = append(sent, sentCase{id: id, body: body})
			}
		}
		if err := conn.Flush(); err != nil {
			t.Fatalf("Flush(th=%d): %v", threshold, err)
		}
		if err := conn.Close(); err != nil {
			t.Fatalf("Close(th=%d): %v", threshold, err)
		}

		raw.mu.Lock()
		gotWire := append([]byte(nil), raw.buf.Bytes()...)
		raw.mu.Unlock()
		if !bytes.Equal(gotWire, wantStream.Bytes()) {
			t.Fatalf("wire bytes mismatch for threshold=%d (got %d bytes, want %d bytes)",
				threshold, len(gotWire), wantStream.Len())
		}

		// Verify Conn.ReadPacket decodes every packet identically on both full-chunk
		// reads (Peek fast path) and 3-byte trickle reads (readBuf slow path).
		for _, chunkSz := range []int{0, 3} {
			rc := NewConn(&trickleReaderConn{data: gotWire, maxChunk: chunkSz})
			rc.SetState(protocol.StatePlay)
			if threshold >= 0 {
				rc.EnableCompression(threshold)
			}
			for idx, sc := range sent {
				pkt, err := rc.ReadPacket()
				if err != nil {
					t.Fatalf("ReadPacket(th=%d, chunk=%d, idx=%d): %v", threshold, chunkSz, idx, err)
				}
				if pkt.ID != sc.id {
					t.Fatalf("ReadPacket(th=%d, chunk=%d, idx=%d) ID=%#x, want %#x", threshold, chunkSz, idx, pkt.ID, sc.id)
				}
				if !bytes.Equal(pkt.Data, sc.body) {
					t.Fatalf("ReadPacket(th=%d, chunk=%d, idx=%d) body len=%d mismatch want len=%d",
						threshold, chunkSz, idx, len(pkt.Data), len(sc.body))
				}
			}
			if _, err := rc.ReadPacket(); !errors.Is(err, io.EOF) {
				t.Fatalf("expected EOF after stream (th=%d, chunk=%d), got %v", threshold, chunkSz, err)
			}
			if cap(rc.readBuf) > maxRetainedEncBufCap {
				t.Fatalf("cap(readBuf)=%d exceeds cap %d", cap(rc.readBuf), maxRetainedEncBufCap)
			}
			_ = rc.Close()
		}
	}
}

func TestConnReadPacketRejectsMalformedCompressedFrames(t *testing.T) {
	const threshold = int32(16)
	validBody := makeBenchmarkPayload(64)
	validFrame := protocol.AppendPacket(nil, threshold, 0x2c, validBody)

	// Helper to wrap raw frame contents with a leading VarInt packet length.
	wrapFrame := func(inner []byte) []byte {
		out := protocol.AppendVarInt(nil, int32(len(inner)))
		return append(out, inner...)
	}

	// 1. dataLen == 0 with payload >= threshold -> ErrBadCompression.
	var uncompTooBig []byte
	uncompTooBig = append(uncompTooBig, 0) // dataLen = 0
	uncompTooBig = protocol.AppendVarInt(uncompTooBig, 0x05)
	uncompTooBig = append(uncompTooBig, make([]byte, threshold)...)

	// 2. dataLen > 0 && dataLen < threshold -> ErrBadCompression.
	var compBelowThresh []byte
	compBelowThresh = protocol.AppendVarInt(compBelowThresh, threshold-1)
	compBelowThresh = append(compBelowThresh, 0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01)

	// 3. Invalid zlib header (bad FCHECK).
	badHeader := append([]byte(nil), validFrame...)
	// Skip packetLen + dataLen (each 1 byte for 64-byte payload).
	r := protocol.NewReader(badHeader)
	_, _ = r.VarInt()
	_, _ = r.VarInt()
	hdrOff := len(badHeader) - r.Remaining()
	badHeader[hdrOff+1] ^= 0x01

	// 4. Corrupt Adler-32 trailer.
	badAdler := append([]byte(nil), validFrame...)
	badAdler[len(badAdler)-1] ^= 0xff

	// 5. Trailing garbage byte after Adler-32.
	r2 := protocol.NewReader(validFrame)
	_, _ = r2.VarInt()
	innerWithGarbage := append(append([]byte(nil), validFrame[len(validFrame)-r2.Remaining():]...), 0xaa)
	trailingGarbage := wrapFrame(innerWithGarbage)

	// 6. Truncated deflate payload.
	r3 := protocol.NewReader(validFrame)
	_, _ = r3.VarInt()
	innerFull := validFrame[len(validFrame)-r3.Remaining():]
	truncated := wrapFrame(innerFull[:len(innerFull)-5])

	// 7. Declared dataLen smaller than actual decompressed payload (extra uncompressed bytes).
	r4 := protocol.NewReader(validFrame)
	_, _ = r4.VarInt()
	origDataLen, _ := r4.VarInt()
	zlibPayload := validFrame[len(validFrame)-r4.Remaining():]
	var wrongDataLenInner []byte
	wrongDataLenInner = protocol.AppendVarInt(wrongDataLenInner, origDataLen-1)
	wrongDataLenInner = append(wrongDataLenInner, zlibPayload...)
	wrongDataLen := wrapFrame(wrongDataLenInner)

	// 8. Oversized packet length > MaxPacketSize.
	oversized := protocol.AppendVarInt(nil, protocol.MaxPacketSize+1)

	cases := []struct {
		name    string
		wire    []byte
		wantErr error
	}{
		{"uncompressed_exceeds_threshold", wrapFrame(uncompTooBig), protocol.ErrBadCompression},
		{"compressed_below_threshold", wrapFrame(compBelowThresh), protocol.ErrBadCompression},
		{"bad_zlib_header", badHeader, protocol.ErrBadCompression},
		{"bad_adler32", badAdler, protocol.ErrBadCompression},
		{"trailing_garbage", trailingGarbage, protocol.ErrBadCompression},
		{"truncated_deflate", truncated, nil}, // any non-nil error
		{"extra_uncompressed_bytes", wrongDataLen, protocol.ErrBadCompression},
		{"oversized_length", oversized, protocol.ErrPacketTooLarge},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewConn(&trickleReaderConn{data: tc.wire})
			c.EnableCompression(threshold)
			defer c.Close()
			_, err := c.ReadPacket()
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAdler32CombineExactness(t *testing.T) {
	lengths := []int{0, 1, 2, 15, 255, 4096, 65520, 65521, 65522, 131072}
	for prefLen := 1; prefLen <= protocol.MaxVarIntLen; prefLen++ {
		prefix := make([]byte, prefLen)
		for i := range prefix {
			prefix[i] = byte(0x80 | (i*37 + 11))
		}
		a1 := adler32.Checksum(prefix)
		for _, bodyLen := range lengths {
			body := makeBenchmarkPayload(bodyLen)
			combined := make([]byte, prefLen+bodyLen)
			copy(combined, prefix)
			copy(combined[prefLen:], body)
			want := adler32.Checksum(combined)
			got := adler32Combine(a1, adler32.Checksum(body), bodyLen)
			if got != want {
				t.Fatalf("adler32Combine(pref=%d, body=%d) = %#08x, want %#08x", prefLen, bodyLen, got, want)
			}
		}
	}
}

func TestConnSendChunkBatchWireExactness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		threshold int32
		encrypt   bool
	}{
		{"raw", -1, false},
		{"compressed_256", 256, false},
		{"compressed_0", 0, false},
		{"encrypted_compressed_256", 256, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := &recordingConn{}
			conn := NewConn(raw)
			defer conn.Close()
			if tc.threshold >= 0 {
				conn.EnableCompression(tc.threshold)
			}
			secret := []byte("fedcba9876543210")
			if tc.encrypt {
				if err := conn.EnableEncryption(secret); err != nil {
					t.Fatal(err)
				}
			}

			frames := make([][]byte, 5)
			originals := make([][]byte, 5)
			var wantPlain bytes.Buffer
			wantPlain.Write(protocol.AppendPacket(nil, tc.threshold, protocol.PlayChunkBatchStart, nil))
			for i := range frames {
				body := makeBenchmarkPayload(512 + i*300)
				binary.BigEndian.PutUint32(body[0:4], uint32(i))
				frames[i] = protocol.AppendPacket(nil, tc.threshold, protocol.PlayLevelChunk, body)
				originals[i] = append([]byte(nil), frames[i]...)
				wantPlain.Write(frames[i])
			}
			finW := protocol.NewWriter(5)
			finW.VarInt(int32(len(frames)))
			wantPlain.Write(protocol.AppendPacket(nil, tc.threshold, protocol.PlayChunkBatchFinished, finW.Bytes()))

			if err := conn.sendChunkBatch(frames); err != nil {
				t.Fatalf("sendChunkBatch: %v", err)
			}
			for i := range frames {
				if !bytes.Equal(frames[i], originals[i]) {
					t.Fatalf("sendChunkBatch mutated caller frame[%d]", i)
				}
			}

			raw.mu.Lock()
			gotWire := append([]byte(nil), raw.buf.Bytes()...)
			raw.mu.Unlock()

			if tc.encrypt {
				block, err := aes.NewCipher(secret)
				if err != nil {
					t.Fatal(err)
				}
				decrypted := make([]byte, len(gotWire))
				newCFB8Decrypter(block, secret).XORKeyStream(decrypted, gotWire)
				gotWire = decrypted
			}
			if !bytes.Equal(gotWire, wantPlain.Bytes()) {
				t.Fatalf("batch wire mismatch: got %d bytes, want %d bytes", len(gotWire), wantPlain.Len())
			}

			// Also verify protocol.ReadPacket decodes exact sequence.
			br := bufio.NewReader(bytes.NewReader(gotWire))
			startPkt, err := protocol.ReadPacket(br, tc.threshold)
			if err != nil || startPkt.ID != protocol.PlayChunkBatchStart {
				t.Fatalf("start packet = (%+v, %v)", startPkt, err)
			}
			for i := range frames {
				pkt, err := protocol.ReadPacket(br, tc.threshold)
				if err != nil || pkt.ID != protocol.PlayLevelChunk {
					t.Fatalf("chunk[%d] = (%+v, %v)", i, pkt, err)
				}
			}
			finPkt, err := protocol.ReadPacket(br, tc.threshold)
			if err != nil || finPkt.ID != protocol.PlayChunkBatchFinished {
				t.Fatalf("finish packet = (%+v, %v)", finPkt, err)
			}
			gotCount, err := finPkt.Body().VarInt()
			if err != nil || gotCount != int32(len(frames)) {
				t.Fatalf("finish count = (%d, %v), want %d", gotCount, err, len(frames))
			}
		})
	}
}

func TestSpiralOrderPrecomputedMatchesFormula(t *testing.T) {
	refSpiral := func(cx, cz int32, radius int) [][2]int32 {
		if radius < 0 {
			radius = 0
		}
		out := make([][2]int32, 0, (2*radius+1)*(2*radius+1))
		out = append(out, [2]int32{cx, cz})
		for r := 1; r <= radius; r++ {
			for x := -r; x <= r; x++ {
				out = append(out, [2]int32{cx + int32(x), cz - int32(r)})
			}
			for z := -r + 1; z <= r; z++ {
				out = append(out, [2]int32{cx + int32(r), cz + int32(z)})
			}
			for x := r - 1; x >= -r; x-- {
				out = append(out, [2]int32{cx + int32(x), cz + int32(r)})
			}
			for z := r - 1; z >= -r+1; z-- {
				out = append(out, [2]int32{cx - int32(r), cz + int32(z)})
			}
		}
		return out
	}

	for _, r := range []int{-1, 0, 1, 2, 5, 16, 17, 20, 21} {
		got := spiralOrder(-7, 13, r)
		want := refSpiral(-7, 13, r)
		if len(got) != len(want) {
			t.Fatalf("radius=%d len=%d, want %d", r, len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("radius=%d idx=%d got=%v, want=%v", r, i, got[i], want[i])
			}
		}
	}
}

func TestConnAndStreamerConcurrentRaceFree(t *testing.T) {
	// 1. Concurrent encrypted + compressed Conn writes, batches, reads, and disconnect.
	serverConn, clientConn := newTCPConnPair(t)
	const threshold = int32(256)
	secret := []byte("0123456789abcdef")
	serverConn.EnableCompression(threshold)
	clientConn.EnableCompression(threshold)
	if err := serverConn.EnableEncryption(secret); err != nil {
		t.Fatal(err)
	}
	if err := clientConn.EnableEncryption(secret); err != nil {
		t.Fatal(err)
	}

	sharedChunk := protocol.AppendPacket(nil, threshold, protocol.PlayLevelChunk, makeBenchmarkPayload(2048))
	sharedOrig := append([]byte(nil), sharedChunk...)
	smallBody := makeBenchmarkPayload(32)
	largeBody := makeBenchmarkPayload(1024)

	readerDone := make(chan int, 1)
	go func() {
		count := 0
		for {
			if _, err := clientConn.ReadPacket(); err != nil {
				readerDone <- count
				return
			}
			count++
		}
	}()

	var writeWG sync.WaitGroup
	for g := 0; g < 6; g++ {
		writeWG.Add(1)
		go func(worker int) {
			defer writeWG.Done()
			for i := 0; i < 40; i++ {
				switch (worker + i) % 4 {
				case 0:
					_ = serverConn.Send(protocol.PlayMoveEntityPosRot, smallBody)
				case 1:
					_ = serverConn.Enqueue(protocol.PlayLevelChunk, largeBody)
				case 2:
					_ = serverConn.SendFramed(sharedChunk)
				case 3:
					_ = serverConn.sendChunkBatch([][]byte{sharedChunk, sharedChunk})
				}
			}
		}(g)
	}
	// Close mid-stream on a second pair as well, after verifying clean flush on first pair.
	writeWG.Wait()
	if err := serverConn.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	_ = serverConn.Close()
	gotPackets := <-readerDone
	_ = clientConn.Close()
	if gotPackets == 0 {
		t.Fatal("client received 0 packets")
	}
	if !bytes.Equal(sharedChunk, sharedOrig) {
		t.Fatal("concurrent encrypted writes mutated sharedChunk")
	}

	// 2. Concurrent streamer recenter + flow-control ACKs + view-distance changes + dimension switch + cancel.
	cache1 := world.NewCache(256, func(cx, cz int32) *world.Chunk {
		return world.NewChunk(cx, cz, world.BiomePlains)
	})
	cache2 := world.NewCache(256, func(cx, cz int32) *world.Chunk {
		return world.NewChunk(cx, cz, world.BiomePlains)
	})
	conn := NewConn(discardNetConn{})
	conn.EnableCompression(256)
	defer conn.Close()

	s := newStreamer(cache1, conn, nil, 3)
	s.poolSize = 4

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		s.run(ctx)
	}()

	var ctrlWG sync.WaitGroup
	ctrlWG.Add(3)
	go func() {
		defer ctrlWG.Done()
		for i := 0; i < 60; i++ {
			s.requestRecenter(int32(i%6), int32((i/3)%6))
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		defer ctrlWG.Done()
		for i := 0; i < 60; i++ {
			s.onChunkBatchReceived(float32(2 + i%8))
			_ = s.isResident(int32(i%4), 0)
			if i == 25 {
				s.setViewDistance(4, 2, 2)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	go func() {
		defer ctrlWG.Done()
		time.Sleep(25 * time.Millisecond)
		s.prepareDimensionSwitch()
		s.switchDimension(cache2, 10, 10)
	}()

	ctrlWG.Wait()
	cancel()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("streamer did not exit after cancel")
	}
	if got := cache1.Stats().Tickets; got != 0 {
		t.Fatalf("cache1 leaked %d tickets", got)
	}
	if got := cache2.Stats().Tickets; got != 0 {
		t.Fatalf("cache2 leaked %d tickets", got)
	}
}
