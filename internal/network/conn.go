// Package network owns the TCP listener and per-connection lifecycle: packet
// framing, zlib compression, optional RSA/AES-CFB8 online-mode encryption and
// Mojang session verification, the handshake/status/login/configuration/play
// state machine, chunk/lighting/entity streaming, and Brigadier command
// dispatch.
package network

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"hash/adler32"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
)

const (
	networkReadTimeout       = 30 * time.Second
	networkWriteTimeout      = 30 * time.Second
	writeDeadlineRefreshStep = 5 * time.Second
	outboundQueueSize        = 256
	maxOutboundBytes         = 8 * 1024 * 1024
	maxRetainedEncBufCap     = 64 * 1024
	maxPooledFrameCap        = 64 * 1024
	connReadBufSize          = 16 * 1024
	streamingReadChunkSize   = 16 * 1024
	maxCompressedHeaderLen   = protocol.MaxVarIntLen * 2
	adler32Mod               = 65521

	// Phase-specific inbound packet size caps (both wire frame and uncompressed).
	maxHandshakeStatusPacketSize = 4 * 1024
	maxLoginPacketSize           = 32 * 1024
	maxConfigPacketSize          = 256 * 1024
)

func maxPacketSizeForState(state protocol.State) int {
	switch state {
	case protocol.StateHandshaking, protocol.StateStatus:
		return maxHandshakeStatusPacketSize
	case protocol.StateLogin:
		return maxLoginPacketSize
	case protocol.StateConfiguration:
		return maxConfigPacketSize
	default:
		return protocol.MaxPacketSize
	}
}

// readExactChunked reads exactly n bytes from r while capping upfront
// allocations at streamingReadChunkSize (16 KiB) and growing incrementally
// (16 KiB -> 32 KiB -> ... -> n) as bytes actually arrive.
func readExactChunked(r io.Reader, n int) ([]byte, error) {
	if n == 0 {
		return emptyPacketData, nil
	}
	if n <= streamingReadChunkSize {
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	buf := make([]byte, 0, streamingReadChunkSize)
	remaining := n
	for remaining > 0 {
		chunk := cap(buf) - len(buf)
		if chunk == 0 {
			nextCap := cap(buf) * 2
			if nextCap > n {
				nextCap = n
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
			chunk = cap(buf) - len(buf)
		}
		if chunk > remaining {
			chunk = remaining
		}
		start := len(buf)
		buf = buf[:start+chunk]
		if _, err := io.ReadFull(r, buf[start:]); err != nil {
			return nil, err
		}
		remaining -= chunk
	}
	return buf, nil
}

var (
	ErrOutboundFull = errors.New("network: outbound queue full")

	emptyPacketData = []byte{}

	doneChanPool = sync.Pool{
		New: func() any {
			return make(chan error, 1)
		},
	}

	connFrameBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 512)
			return &b
		},
	}

	batchSlicePool = sync.Pool{
		New: func() any {
			s := make([][]byte, 0, 16)
			return &s
		},
	}

	connZlibWriterPool = sync.Pool{
		New: func() any {
			return &pooledConnZlibWriter{zw: zlib.NewWriter(io.Discard)}
		},
	}
)

type sliceWriter struct {
	buf []byte
}

func (w *sliceWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}

type pooledConnZlibWriter struct {
	zw    *zlib.Writer
	sw    sliceWriter
	idBuf [protocol.MaxVarIntLen]byte
}

func acquireFrameBuf() *[]byte {
	return connFrameBufPool.Get().(*[]byte)
}

func releaseFrameBuf(bp *[]byte) {
	if bp == nil {
		return
	}
	if cap(*bp) <= maxPooledFrameCap {
		*bp = (*bp)[:0]
		connFrameBufPool.Put(bp)
	}
}

func acquireBatchSlice() *[][]byte {
	return batchSlicePool.Get().(*[][]byte)
}

func releaseBatchSlice(sp *[][]byte) {
	if sp == nil {
		return
	}
	s := *sp
	if cap(s) <= 128 {
		clear(s)
		*sp = s[:0]
		batchSlicePool.Put(sp)
	}
}

type outboundPacket struct {
	frame        []byte
	frames       [][]byte
	pooled       *[]byte
	pooledFrames *[][]byte
	total        int
	done         chan error
}

// connDeadlineReader lazily applies networkReadTimeout to c.raw only when
// ReadPacket actually needs to refill c.br from the underlying socket.
type connDeadlineReader struct {
	c *Conn
}

func (r *connDeadlineReader) Read(p []byte) (int, error) {
	c := r.c
	if c.inReadPacket && !c.readDeadlineSet {
		if err := c.raw.SetReadDeadline(time.Now().Add(networkReadTimeout)); err != nil {
			return 0, err
		}
		c.readDeadlineSet = true
	}
	return c.raw.Read(p)
}

// Conn wraps a TCP connection with buffered reads and tracks protocol state.
type Conn struct {
	raw   net.Conn
	br    *bufio.Reader
	state protocol.State

	// compressionThreshold is -1 until Set Compression is negotiated.
	compressionThreshold int32

	// Profile is populated once the client identifies during login.
	Profile server.Profile

	// Login handshake state (owned by the read loop goroutine).
	loginStep   uint8
	loginName   string
	verifyToken []byte
	loginProps  []sessionProperty

	// Read-path reusable state (owned solely by the read loop goroutine).
	inReadPacket    bool
	readDeadlineSet bool
	readBuf         []byte
	fr              io.ReadCloser
	zbr             bytes.Reader
	zidBuf          [protocol.MaxVarIntLen]byte
	zextra          [1]byte

	encEnabled atomic.Bool
	encMu      sync.Mutex
	enc        cipher.Stream
	encBuf     []byte

	outbound     chan outboundPacket
	done         chan struct{}
	writerDone   chan struct{}
	closeOnce    sync.Once
	outboundMu   sync.Mutex
	pendingBytes int
}

// NewConn wraps a raw TCP connection.
func NewConn(raw net.Conn) *Conn {
	c := &Conn{
		raw:                  raw,
		state:                protocol.StateHandshaking,
		compressionThreshold: -1,
		outbound:             make(chan outboundPacket, outboundQueueSize),
		done:                 make(chan struct{}),
		writerDone:           make(chan struct{}),
	}
	c.br = bufio.NewReaderSize(&connDeadlineReader{c: c}, connReadBufSize)
	go c.writeLoop()
	return c
}

// State returns the current protocol state.
func (c *Conn) State() protocol.State { return c.state }

// SetState transitions to a new protocol state.
func (c *Conn) SetState(s protocol.State) { c.state = s }

// EnableCompression sets the compression threshold for all subsequent packets.
// The caller must send the Set Compression packet (uncompressed) first.
func (c *Conn) EnableCompression(threshold int32) { c.compressionThreshold = threshold }

// CompressionEnabled reports whether compression is active.
func (c *Conn) CompressionEnabled() bool { return c.compressionThreshold >= 0 }

// EnableEncryption activates AES-128/CFB8 link encryption using sharedSecret as
// both the key and the IV, matching Minecraft's post-EncryptionResponse stream.
func (c *Conn) EnableEncryption(sharedSecret []byte) error {
	if len(sharedSecret) != aes.BlockSize {
		return errors.New("network: invalid shared secret length")
	}
	block, err := aes.NewCipher(sharedSecret)
	if err != nil {
		return err
	}
	dec := newCFB8Decrypter(block, sharedSecret)
	enc := newCFB8Encrypter(block, sharedSecret)

	c.encMu.Lock()
	c.enc = enc
	c.encMu.Unlock()
	c.encEnabled.Store(true)

	c.br = bufio.NewReaderSize(cipher.StreamReader{S: dec, R: c.br}, connReadBufSize)
	return nil
}

// EncryptionEnabled reports whether link encryption is active.
func (c *Conn) EncryptionEnabled() bool {
	if !c.encEnabled.Load() {
		return false
	}
	c.encMu.Lock()
	defer c.encMu.Unlock()
	return c.enc != nil
}

// RemoteAddr returns the peer address for logging.
func (c *Conn) RemoteAddr() net.Addr { return c.raw.RemoteAddr() }

// ReadPacket reads the next frame using the current compression settings.
func (c *Conn) ReadPacket() (protocol.Packet, error) {
	c.inReadPacket = true
	c.readDeadlineSet = false
	pkt, err := c.readPacketFast(c.compressionThreshold)
	c.inReadPacket = false
	if c.readDeadlineSet {
		c.readDeadlineSet = false
		_ = c.raw.SetReadDeadline(time.Time{})
	}
	return pkt, err
}

func (c *Conn) readPacketFast(threshold int32) (protocol.Packet, error) {
	maxSize := maxPacketSizeForState(c.state)

	length, _, err := readVarIntBufio(c.br)
	if err != nil {
		return protocol.Packet{}, err
	}
	if length < 0 || int(length) > maxSize {
		return protocol.Packet{}, protocol.ErrPacketTooLarge
	}
	if length == 0 {
		return protocol.Packet{}, protocol.ErrShortBuffer
	}

	n := int(length)
	if threshold < 0 {
		if n <= c.br.Size() && c.br.Buffered() >= n {
			peek, err := c.br.Peek(n)
			if err != nil {
				return protocol.Packet{}, err
			}
			id, idLen, err := readVarIntSlice(peek)
			_, _ = c.br.Discard(n)
			if err != nil {
				return protocol.Packet{}, err
			}
			bodyLen := n - idLen
			if bodyLen == 0 {
				return protocol.Packet{ID: id, Data: emptyPacketData}, nil
			}
			body := make([]byte, bodyLen)
			copy(body, peek[idLen:])
			return protocol.Packet{ID: id, Data: body}, nil
		}
		frame, err := readExactChunked(c.br, n)
		if err != nil {
			return protocol.Packet{}, err
		}
		id, idLen, err := readVarIntSlice(frame)
		if err != nil {
			return protocol.Packet{}, err
		}
		return protocol.Packet{ID: id, Data: frame[idLen:]}, nil
	}

	// Compressed mode: zero-copy directly from bufio.Reader when already buffered.
	if n <= c.br.Size() && c.br.Buffered() >= n {
		peek, err := c.br.Peek(n)
		if err != nil {
			return protocol.Packet{}, err
		}
		pkt, err := c.parseCompressedFrame(peek, threshold, true)
		_, _ = c.br.Discard(n)
		return pkt, err
	}

	if n <= streamingReadChunkSize {
		if cap(c.readBuf) < n {
			c.readBuf = make([]byte, n)
		}
		frame := c.readBuf[:n]
		if _, err := io.ReadFull(c.br, frame); err != nil {
			return protocol.Packet{}, err
		}
		return c.parseCompressedFrame(frame, threshold, true)
	}

	if cap(c.readBuf) > maxRetainedEncBufCap {
		c.readBuf = nil
	}
	frame, err := readExactChunked(c.br, n)
	if err != nil {
		return protocol.Packet{}, err
	}
	return c.parseCompressedFrame(frame, threshold, false)
}

func (c *Conn) parseCompressedFrame(frame []byte, threshold int32, copyUncompressed bool) (protocol.Packet, error) {
	dataLen, hdrLen, err := readVarIntSlice(frame)
	if err != nil {
		return protocol.Packet{}, err
	}
	payload := frame[hdrLen:]

	if dataLen == 0 {
		// Stored uncompressed.
		if len(payload) >= int(threshold) {
			return protocol.Packet{}, protocol.ErrBadCompression
		}
		id, idLen, err := readVarIntSlice(payload)
		if err != nil {
			return protocol.Packet{}, err
		}
		rawBody := payload[idLen:]
		if len(rawBody) == 0 {
			return protocol.Packet{ID: id, Data: emptyPacketData}, nil
		}
		if !copyUncompressed {
			return protocol.Packet{ID: id, Data: rawBody}, nil
		}
		owned := make([]byte, len(rawBody))
		copy(owned, rawBody)
		return protocol.Packet{ID: id, Data: owned}, nil
	}

	maxSize := maxPacketSizeForState(c.state)
	if dataLen < 0 || int(dataLen) > maxSize {
		return protocol.Packet{}, protocol.ErrPacketTooLarge
	}
	if dataLen < threshold {
		return protocol.Packet{}, protocol.ErrBadCompression
	}

	// RFC 1950 zlib stream: 2-byte header + deflate blocks + 4-byte Adler-32.
	if len(payload) < 6 {
		return protocol.Packet{}, protocol.ErrBadCompression
	}
	cmf := payload[0]
	flg := payload[1]
	if (uint16(cmf)<<8|uint16(flg))%31 != 0 || cmf&0x0f != 8 || cmf>>4 > 7 || flg&0x20 != 0 {
		return protocol.Packet{}, protocol.ErrBadCompression
	}

	c.zbr.Reset(payload[2:])
	if c.fr == nil {
		c.fr = flate.NewReader(&c.zbr)
	} else if err := c.fr.(flate.Resetter).Reset(&c.zbr, nil); err != nil {
		c.zbr.Reset(nil)
		return protocol.Packet{}, err
	}

	// Decode packet ID VarInt directly from the deflate stream so the body slice
	// allocation is sized to exact bodyLen (avoiding size-class overshoot for
	// power-of-two payloads like 4096 B).
	var idVal uint32
	idLen := 0
	maxIDBytes := protocol.MaxVarIntLen
	if int(dataLen) < maxIDBytes {
		maxIDBytes = int(dataLen)
	}
	idDone := false
	for idLen < maxIDBytes {
		rn, rerr := c.fr.Read(c.zidBuf[idLen : idLen+1])
		if rn == 1 {
			b := c.zidBuf[idLen]
			idVal |= uint32(b&0x7f) << (7 * uint(idLen))
			idLen++
			if b < 0x80 {
				idDone = true
				break
			}
			continue
		}
		if rerr != nil {
			_ = c.fr.Close()
			c.zbr.Reset(nil)
			if rerr == io.EOF {
				return protocol.Packet{}, io.ErrUnexpectedEOF
			}
			return protocol.Packet{}, rerr
		}
	}
	if !idDone {
		_ = c.fr.Close()
		c.zbr.Reset(nil)
		if idLen == protocol.MaxVarIntLen {
			return protocol.Packet{}, protocol.ErrVarIntTooBig
		}
		return protocol.Packet{}, protocol.ErrShortBuffer
	}

	bodyLen := int(dataLen) - idLen
	var body []byte
	var gotSum uint32
	if bodyLen == 0 {
		body = emptyPacketData
		gotSum = adler32.Checksum(c.zidBuf[:idLen])
	} else if bodyLen <= streamingReadChunkSize {
		body = make([]byte, bodyLen)
		if _, err := io.ReadFull(c.fr, body); err != nil {
			_ = c.fr.Close()
			c.zbr.Reset(nil)
			return protocol.Packet{}, err
		}
		gotSum = adler32Combine(adler32.Checksum(c.zidBuf[:idLen]), adler32.Checksum(body), bodyLen)
	} else {
		// Stream decompression in growing chunks (16 KiB -> 32 KiB -> ... -> bodyLen)
		// via io.LimitReader and incremental Adler-32 so a forged large dataLen
		// cannot trigger an upfront multi-megabyte allocation before failing.
		sum := adler32.New()
		_, _ = sum.Write(c.zidBuf[:idLen])
		lr := io.LimitReader(c.fr, int64(bodyLen))
		body = make([]byte, 0, streamingReadChunkSize)
		remaining := bodyLen
		for remaining > 0 {
			chunk := cap(body) - len(body)
			if chunk == 0 {
				nextCap := cap(body) * 2
				if nextCap > bodyLen {
					nextCap = bodyLen
				}
				grown := make([]byte, len(body), nextCap)
				copy(grown, body)
				body = grown
				chunk = cap(body) - len(body)
			}
			if chunk > remaining {
				chunk = remaining
			}
			start := len(body)
			body = body[:start+chunk]
			if _, err := io.ReadFull(lr, body[start:]); err != nil {
				_ = c.fr.Close()
				c.zbr.Reset(nil)
				return protocol.Packet{}, err
			}
			_, _ = sum.Write(body[start:])
			remaining -= chunk
		}
		gotSum = sum.Sum32()
	}

	if rn, rerr := c.fr.Read(c.zextra[:]); rn != 0 || rerr != io.EOF {
		_ = c.fr.Close()
		c.zbr.Reset(nil)
		return protocol.Packet{}, protocol.ErrBadCompression
	}
	if err := c.fr.Close(); err != nil {
		c.zbr.Reset(nil)
		return protocol.Packet{}, protocol.ErrBadCompression
	}
	// Exactly the 4-byte Adler-32 trailer must remain unconsumed after deflate EOF.
	if c.zbr.Len() != 4 {
		c.zbr.Reset(nil)
		return protocol.Packet{}, protocol.ErrBadCompression
	}
	c.zbr.Reset(nil)

	wantSum := binary.BigEndian.Uint32(payload[len(payload)-4:])
	if gotSum != wantSum {
		return protocol.Packet{}, protocol.ErrBadCompression
	}

	return protocol.Packet{ID: int32(idVal), Data: body}, nil
}

// adler32Combine computes adler32(a || b) from a1=adler32(a), a2=adler32(b), and len(b).
func adler32Combine(a1, a2 uint32, len2 int) uint32 {
	s1a := uint64(a1 & 0xffff)
	s2a := uint64(a1 >> 16)
	s1b := uint64(a2 & 0xffff)
	s2b := uint64(a2 >> 16)
	s1 := (s1a + s1b + adler32Mod - 1) % adler32Mod
	s2 := (s2a + s2b + ((s1a+adler32Mod-1)%adler32Mod)*(uint64(len2)%adler32Mod)) % adler32Mod
	return uint32(s2<<16 | s1)
}

func readVarIntBufio(br *bufio.Reader) (int32, int, error) {
	b0, err := br.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	if b0 < 0x80 {
		return int32(b0), 1, nil
	}
	b1, err := br.ReadByte()
	if err != nil {
		return 0, 1, err
	}
	if b1 < 0x80 {
		return int32(uint32(b0&0x7f) | uint32(b1)<<7), 2, nil
	}
	result := uint32(b0&0x7f) | uint32(b1&0x7f)<<7
	for i := 2; i < protocol.MaxVarIntLen; i++ {
		b, err := br.ReadByte()
		if err != nil {
			return 0, i, err
		}
		result |= uint32(b&0x7f) << (7 * uint(i))
		if b < 0x80 {
			return int32(result), i + 1, nil
		}
	}
	return 0, protocol.MaxVarIntLen, protocol.ErrVarIntTooBig
}

func readVarIntSlice(buf []byte) (int32, int, error) {
	if len(buf) == 0 {
		return 0, 0, protocol.ErrShortBuffer
	}
	b0 := buf[0]
	if b0 < 0x80 {
		return int32(b0), 1, nil
	}
	if len(buf) < 2 {
		return 0, 1, protocol.ErrShortBuffer
	}
	b1 := buf[1]
	if b1 < 0x80 {
		return int32(uint32(b0&0x7f) | uint32(b1)<<7), 2, nil
	}
	result := uint32(b0&0x7f) | uint32(b1&0x7f)<<7
	for i := 2; i < protocol.MaxVarIntLen; i++ {
		if i >= len(buf) {
			return 0, i, protocol.ErrShortBuffer
		}
		b := buf[i]
		result |= uint32(b&0x7f) << (7 * uint(i))
		if b < 0x80 {
			return int32(result), i + 1, nil
		}
	}
	return 0, protocol.MaxVarIntLen, protocol.ErrVarIntTooBig
}

// putVarInt writes v into dst (which must have capacity >= VarIntLen(v)) and
// returns the number of bytes written.
func putVarInt(dst []byte, v int32) int {
	u := uint32(v)
	if u < 1<<7 {
		dst[0] = byte(u)
		return 1
	}
	if u < 1<<14 {
		dst[0] = byte(u) | 0x80
		dst[1] = byte(u >> 7)
		return 2
	}
	if u < 1<<21 {
		dst[0] = byte(u) | 0x80
		dst[1] = byte(u>>7) | 0x80
		dst[2] = byte(u >> 14)
		return 3
	}
	if u < 1<<28 {
		dst[0] = byte(u) | 0x80
		dst[1] = byte(u>>7) | 0x80
		dst[2] = byte(u>>14) | 0x80
		dst[3] = byte(u >> 21)
		return 4
	}
	dst[0] = byte(u) | 0x80
	dst[1] = byte(u>>7) | 0x80
	dst[2] = byte(u>>14) | 0x80
	dst[3] = byte(u>>21) | 0x80
	dst[4] = byte(u >> 28)
	return 5
}

// framePacketPooled encodes a full protocol 775 frame into a pooled buffer with
// zero intermediate copies on both uncompressed and zlib-compressed paths.
// On success, *bp holds the base backing array starting at index 0.
func framePacketPooled(threshold int32, id int32, body []byte) (frame []byte, bp *[]byte, err error) {
	idLen := protocol.VarIntLen(id)
	rawLen := idLen + len(body)

	if threshold < 0 {
		lenBytes := protocol.VarIntLen(int32(rawLen))
		frameLen := lenBytes + rawLen
		bp = acquireFrameBuf()
		buf := *bp
		if cap(buf) < frameLen {
			buf = make([]byte, frameLen)
		} else {
			buf = buf[:frameLen]
		}
		pos := putVarInt(buf, int32(rawLen))
		pos += putVarInt(buf[pos:], id)
		copy(buf[pos:], body)
		*bp = buf[:0]
		return buf, bp, nil
	}

	if rawLen < int(threshold) {
		payloadLen := 1 + rawLen
		lenBytes := protocol.VarIntLen(int32(payloadLen))
		frameLen := lenBytes + payloadLen
		bp = acquireFrameBuf()
		buf := *bp
		if cap(buf) < frameLen {
			buf = make([]byte, frameLen)
		} else {
			buf = buf[:frameLen]
		}
		pos := putVarInt(buf, int32(payloadLen))
		buf[pos] = 0
		pos++
		pos += putVarInt(buf[pos:], id)
		copy(buf[pos:], body)
		*bp = buf[:0]
		return buf, bp, nil
	}

	// Above threshold: reserve maxCompressedHeaderLen leading bytes, stream
	// zlib directly into the slice, then backfill the exact length VarInts.
	bp = acquireFrameBuf()
	buf := *bp
	if cap(buf) < maxCompressedHeaderLen {
		buf = make([]byte, maxCompressedHeaderLen, 512)
	} else {
		buf = buf[:maxCompressedHeaderLen]
	}

	pw := connZlibWriterPool.Get().(*pooledConnZlibWriter)
	pw.sw.buf = buf
	pw.zw.Reset(&pw.sw)

	idN := putVarInt(pw.idBuf[:], id)
	if _, err := pw.zw.Write(pw.idBuf[:idN]); err != nil {
		_ = pw.zw.Close()
		pw.sw.buf = nil
		pw.zw.Reset(io.Discard)
		releaseFrameBuf(bp)
		return nil, nil, err
	}
	if len(body) > 0 {
		if _, err := pw.zw.Write(body); err != nil {
			_ = pw.zw.Close()
			pw.sw.buf = nil
			pw.zw.Reset(io.Discard)
			releaseFrameBuf(bp)
			return nil, nil, err
		}
	}
	if err := pw.zw.Close(); err != nil {
		pw.sw.buf = nil
		pw.zw.Reset(io.Discard)
		releaseFrameBuf(bp)
		return nil, nil, err
	}

	buf = pw.sw.buf
	pw.sw.buf = nil
	pw.zw.Reset(io.Discard)
	connZlibWriterPool.Put(pw)

	compLen := len(buf) - maxCompressedHeaderLen
	dataLen := int32(rawLen)
	payloadLen := int32(protocol.VarIntLen(dataLen) + compLen)
	hdrLen := protocol.VarIntLen(payloadLen) + protocol.VarIntLen(dataLen)
	start := maxCompressedHeaderLen - hdrLen

	pos := start
	pos += putVarInt(buf[pos:], payloadLen)
	putVarInt(buf[pos:], dataLen)

	*bp = buf[:0]
	return buf[start:], bp, nil
}

// Send queues a packet and waits until the connection's sole writer has put it
// on the wire. Waiting preserves state-machine ordering while keeping all socket
// writes serialized through the bounded outbound queue.
func (c *Conn) Send(id int32, body []byte) error {
	frame, bp, err := framePacketPooled(c.compressionThreshold, id, body)
	if err != nil {
		return err
	}
	return c.sendPacket(outboundPacket{frame: frame, pooled: bp, total: len(frame)}, true)
}

// Enqueue adds a packet without waiting for the socket. Server broadcasts use
// it so one slow recipient cannot stall the world or another connection. A
// client that exceeds the bounded queue is disconnected.
func (c *Conn) Enqueue(id int32, body []byte) error {
	frame, bp, err := framePacketPooled(c.compressionThreshold, id, body)
	if err != nil {
		return err
	}
	return c.sendPacket(outboundPacket{frame: frame, pooled: bp, total: len(frame)}, false)
}

// SendWriter writes a packet whose body was built with a protocol.Writer.
func (c *Conn) SendWriter(id int32, w *protocol.Writer) error {
	return c.Send(id, w.Bytes())
}

// SendFramed writes an already-framed packet (e.g. a cached chunk) verbatim.
// The frame must have been built for this connection's compression threshold.
// Safe for concurrent use.
func (c *Conn) SendFramed(frame []byte) error {
	return c.sendPacket(outboundPacket{frame: frame, total: len(frame)}, true)
}

// Flush waits until all previously enqueued packets have been written by the
// connection's writer goroutine.
func (c *Conn) Flush() error {
	return c.sendPacket(outboundPacket{}, true)
}

// sendChunkBatch writes PlayChunkBatchStart, all pre-framed chunk packets, and
// PlayChunkBatchFinished(len(frames)) atomically in a single outbound handoff
// to amortize channel, lock, deadline, and write syscall overhead.
func (c *Conn) sendChunkBatch(frames [][]byte) error {
	if len(frames) == 0 {
		return nil
	}
	totalFramesBytes := 0
	for _, f := range frames {
		totalFramesBytes += len(f)
	}
	// If the batch alone is unusually large relative to maxOutboundBytes, fall
	// back to sequential sends so per-frame draining keeps pendingBytes bounded.
	if totalFramesBytes > maxOutboundBytes/2 {
		if err := c.Send(protocol.PlayChunkBatchStart, nil); err != nil {
			return err
		}
		for _, f := range frames {
			if err := c.SendFramed(f); err != nil {
				return err
			}
		}
		var finBuf [protocol.MaxVarIntLen]byte
		finN := putVarInt(finBuf[:], int32(len(frames)))
		return c.Send(protocol.PlayChunkBatchFinished, finBuf[:finN])
	}

	threshold := c.compressionThreshold
	bp := acquireFrameBuf()
	buf := (*bp)[:0]
	var startEnd int
	batchCount := int32(len(frames))
	startIDLen := protocol.VarIntLen(protocol.PlayChunkBatchStart)
	finIDLen := protocol.VarIntLen(protocol.PlayChunkBatchFinished)
	finBodyLen := protocol.VarIntLen(batchCount)
	finRawLen := finIDLen + finBodyLen

	// Fast path (covers threshold == -1 and standard threshold == 256):
	// neither PlayChunkBatchStart nor PlayChunkBatchFinished hits compression.
	if threshold < 0 || (startIDLen < int(threshold) && finRawLen < int(threshold)) {
		need := 32
		if cap(buf) < need {
			buf = make([]byte, need)
		} else {
			buf = buf[:need]
		}
		pos := 0
		if threshold < 0 {
			pos += putVarInt(buf[pos:], int32(startIDLen))
			pos += putVarInt(buf[pos:], protocol.PlayChunkBatchStart)
			startEnd = pos
			pos += putVarInt(buf[pos:], int32(finRawLen))
			pos += putVarInt(buf[pos:], protocol.PlayChunkBatchFinished)
			pos += putVarInt(buf[pos:], batchCount)
		} else {
			pos += putVarInt(buf[pos:], int32(1+startIDLen))
			buf[pos] = 0
			pos++
			pos += putVarInt(buf[pos:], protocol.PlayChunkBatchStart)
			startEnd = pos
			pos += putVarInt(buf[pos:], int32(1+finRawLen))
			buf[pos] = 0
			pos++
			pos += putVarInt(buf[pos:], protocol.PlayChunkBatchFinished)
			pos += putVarInt(buf[pos:], batchCount)
		}
		buf = buf[:pos]
	} else {
		var finBody [protocol.MaxVarIntLen]byte
		finBodyN := putVarInt(finBody[:], batchCount)
		var err error
		buf, err = protocol.AppendPacketErr(buf, threshold, protocol.PlayChunkBatchStart, nil)
		if err != nil {
			releaseFrameBuf(bp)
			return err
		}
		startEnd = len(buf)
		buf, err = protocol.AppendPacketErr(buf, threshold, protocol.PlayChunkBatchFinished, finBody[:finBodyN])
		if err != nil {
			releaseFrameBuf(bp)
			return err
		}
	}
	startFrame := buf[:startEnd]
	finishFrame := buf[startEnd:]
	*bp = buf[:0]

	sp := acquireBatchSlice()
	batch := (*sp)[:0]
	batch = append(batch, startFrame)
	batch = append(batch, frames...)
	batch = append(batch, finishFrame)
	*sp = batch

	total := len(startFrame) + totalFramesBytes + len(finishFrame)
	return c.sendPacket(outboundPacket{
		frames:       batch,
		pooled:       bp,
		pooledFrames: sp,
		total:        total,
	}, true)
}

func (c *Conn) sendPacket(packet outboundPacket, wait bool) error {
	var done chan error
	if wait {
		done = doneChanPool.Get().(chan error)
		packet.done = done
	}
	c.outboundMu.Lock()
	if c.pendingBytes+packet.total > maxOutboundBytes {
		c.outboundMu.Unlock()
		releaseFrameBuf(packet.pooled)
		releaseBatchSlice(packet.pooledFrames)
		if done != nil {
			doneChanPool.Put(done)
		}
		c.abort()
		return ErrOutboundFull
	}
	select {
	case <-c.done:
		c.outboundMu.Unlock()
		releaseFrameBuf(packet.pooled)
		releaseBatchSlice(packet.pooledFrames)
		if done != nil {
			doneChanPool.Put(done)
		}
		return net.ErrClosed
	case c.outbound <- packet:
		c.pendingBytes += packet.total
		c.outboundMu.Unlock()
	default:
		c.outboundMu.Unlock()
		releaseFrameBuf(packet.pooled)
		releaseBatchSlice(packet.pooledFrames)
		if done != nil {
			doneChanPool.Put(done)
		}
		c.abort()
		return ErrOutboundFull
	}
	if done == nil {
		return nil
	}
	select {
	case err := <-done:
		doneChanPool.Put(done)
		return err
	case <-c.done:
		select {
		case err := <-done:
			doneChanPool.Put(done)
			return err
		default:
			// Do not return done to pool here: writeLoop or failPending may
			// still send to it concurrently.
			return net.ErrClosed
		}
	}
}

func (c *Conn) writeLoop() {
	defer close(c.writerDone)
	batch := make([]outboundPacket, 0, 64)
	var coalesceBuf []byte
	var nextDeadlineRefresh time.Time
	for {
		batch = batch[:0]
		select {
		case packet := <-c.outbound:
			batch = append(batch, packet)
		case <-c.done:
			c.failPending(net.ErrClosed)
			return
		}

	Drain:
		for len(batch) < cap(batch) {
			select {
			case packet := <-c.outbound:
				batch = append(batch, packet)
			default:
				break Drain
			}
		}

		totalBytes := 0
		for i := range batch {
			totalBytes += batch[i].total
		}

		var err error
		if totalBytes > 0 {
			now := time.Now()
			if nextDeadlineRefresh.IsZero() || now.After(nextDeadlineRefresh) {
				if err = c.raw.SetWriteDeadline(now.Add(networkWriteTimeout)); err == nil {
					nextDeadlineRefresh = now.Add(writeDeadlineRefreshStep)
				}
			}
			if err == nil {
				err, coalesceBuf = c.writeBatch(batch, totalBytes, coalesceBuf)
			}
		}

		if totalBytes > 0 {
			c.outboundMu.Lock()
			c.pendingBytes -= totalBytes
			c.outboundMu.Unlock()
		}

		for i := range batch {
			pkt := batch[i]
			releaseFrameBuf(pkt.pooled)
			releaseBatchSlice(pkt.pooledFrames)
			if pkt.done != nil {
				pkt.done <- err
			}
			batch[i] = outboundPacket{}
		}

		if err != nil {
			c.abort()
			c.failPending(err)
			return
		}
	}
}

func (c *Conn) writeBatch(batch []outboundPacket, totalBytes int, coalesceBuf []byte) (error, []byte) {
	if !c.encEnabled.Load() {
		return c.writeBatchPlain(batch, totalBytes, coalesceBuf)
	}
	return c.writeBatchEncrypted(batch), coalesceBuf
}

func (c *Conn) writeBatchPlain(batch []outboundPacket, totalBytes int, coalesceBuf []byte) (error, []byte) {
	// Single plain frame fast path: zero copy directly to c.raw.
	if len(batch) == 1 && len(batch[0].frames) == 0 {
		if len(batch[0].frame) == 0 {
			return nil, coalesceBuf
		}
		return writeAll(c.raw, batch[0].frame), coalesceBuf
	}

	// Small combined burst: coalesce into a single write syscall.
	if totalBytes <= maxRetainedEncBufCap {
		if cap(coalesceBuf) < totalBytes {
			coalesceBuf = make([]byte, 0, totalBytes)
		}
		coalesceBuf = coalesceBuf[:0]
		for i := range batch {
			if len(batch[i].frames) > 0 {
				for _, f := range batch[i].frames {
					coalesceBuf = append(coalesceBuf, f...)
				}
			} else if len(batch[i].frame) > 0 {
				coalesceBuf = append(coalesceBuf, batch[i].frame...)
			}
		}
		return writeAll(c.raw, coalesceBuf), coalesceBuf
	}

	// Large burst (> 64 KiB): pack small runs into coalesceBuf up to
	// maxRetainedEncBufCap and stream oversized frames directly.
	if cap(coalesceBuf) < maxRetainedEncBufCap {
		coalesceBuf = make([]byte, 0, maxRetainedEncBufCap)
	}
	coalesceBuf = coalesceBuf[:0]

	emit := func(f []byte) error {
		if len(f) == 0 {
			return nil
		}
		if len(f) > maxRetainedEncBufCap {
			if len(coalesceBuf) > 0 {
				if err := writeAll(c.raw, coalesceBuf); err != nil {
					return err
				}
				coalesceBuf = coalesceBuf[:0]
			}
			return writeAll(c.raw, f)
		}
		if len(coalesceBuf)+len(f) > maxRetainedEncBufCap {
			if err := writeAll(c.raw, coalesceBuf); err != nil {
				return err
			}
			coalesceBuf = coalesceBuf[:0]
		}
		coalesceBuf = append(coalesceBuf, f...)
		return nil
	}

	for i := range batch {
		if len(batch[i].frames) > 0 {
			for _, f := range batch[i].frames {
				if err := emit(f); err != nil {
					return err, coalesceBuf
				}
			}
		} else if len(batch[i].frame) > 0 {
			if err := emit(batch[i].frame); err != nil {
				return err, coalesceBuf
			}
		}
	}
	if len(coalesceBuf) > 0 {
		if err := writeAll(c.raw, coalesceBuf); err != nil {
			return err, coalesceBuf
		}
	}
	return nil, coalesceBuf
}

func (c *Conn) writeBatchEncrypted(batch []outboundPacket) error {
	for i := range batch {
		if len(batch[i].frames) > 0 {
			for _, f := range batch[i].frames {
				if len(f) == 0 {
					continue
				}
				if err := c.writeOneEncrypted(f); err != nil {
					return err
				}
			}
		} else if len(batch[i].frame) > 0 {
			if err := c.writeOneEncrypted(batch[i].frame); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Conn) writeOneEncrypted(frame []byte) error {
	c.encMu.Lock()
	if c.enc != nil {
		var buf []byte
		if len(frame) <= maxRetainedEncBufCap {
			if cap(c.encBuf) < len(frame) || cap(c.encBuf) > maxRetainedEncBufCap {
				c.encBuf = make([]byte, len(frame))
			}
			buf = c.encBuf[:len(frame)]
		} else {
			// Avoid pinning multi-megabyte spike buffers for the lifetime of
			// the connection; encrypt oversized frames into a one-shot slice.
			buf = make([]byte, len(frame))
			if cap(c.encBuf) > maxRetainedEncBufCap {
				c.encBuf = nil
			}
		}
		c.enc.XORKeyStream(buf, frame)
		frame = buf
	}
	c.encMu.Unlock()

	return writeAll(c.raw, frame)
}

func writeAll(w io.Writer, frame []byte) error {
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(frame) {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

func (c *Conn) failPending(err error) {
	for {
		select {
		case packet := <-c.outbound:
			if packet.total > 0 {
				c.outboundMu.Lock()
				c.pendingBytes -= packet.total
				c.outboundMu.Unlock()
			}
			releaseFrameBuf(packet.pooled)
			releaseBatchSlice(packet.pooledFrames)
			if packet.done != nil {
				packet.done <- err
			}
		default:
			return
		}
	}
}

func (c *Conn) abort() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.raw.Close()
	})
}

// CompressionThreshold returns the active threshold (-1 if disabled).
func (c *Conn) CompressionThreshold() int32 { return c.compressionThreshold }

// Close stops the writer and closes the underlying connection.
func (c *Conn) Close() error {
	c.abort()
	<-c.writerDone
	return nil
}
