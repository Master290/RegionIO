package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"io"
	"slices"
	"sync"
)

const (
	maxPooledZlibBufCap   = 64 * 1024
	initialFrameReadChunk = 16 * 1024
)

// readExactChunked reads exactly n bytes from r without upfront multi-megabyte
// allocation. Payloads <= initialFrameReadChunk take a single-allocation fast
// path; larger payloads grow incrementally (16 KiB -> 32 KiB -> ... -> n) so
// truncated or forged length headers allocate at most 16 KiB before failing.
func readExactChunked(r io.Reader, n int) ([]byte, error) {
	if n == 0 {
		return []byte{}, nil
	}
	if n <= initialFrameReadChunk {
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}

	buf := make([]byte, 0, initialFrameReadChunk)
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

type pooledZlibWriter struct {
	zw    *zlib.Writer
	idBuf [MaxVarIntLen]byte
}

type pooledZlibReader struct {
	zr    io.ReadCloser
	br    bytes.Reader
	extra [1]byte
}

var (
	zlibWriterPool = sync.Pool{
		New: func() any {
			return &pooledZlibWriter{zw: zlib.NewWriter(io.Discard)}
		},
	}
	zlibBufPool = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
	frameBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 512)
			return &b
		},
	}
	zlibReaderPool sync.Pool
)

func acquireZlibReader(payload []byte) (*pooledZlibReader, error) {
	if v := zlibReaderPool.Get(); v != nil {
		p := v.(*pooledZlibReader)
		p.br.Reset(payload)
		if resetter, ok := p.zr.(zlib.Resetter); ok {
			if err := resetter.Reset(&p.br, nil); err != nil {
				p.br.Reset(nil)
				zlibReaderPool.Put(p)
				return nil, err
			}
			return p, nil
		}
	}
	p := &pooledZlibReader{}
	p.br.Reset(payload)
	zr, err := zlib.NewReader(&p.br)
	if err != nil {
		p.br.Reset(nil)
		return nil, err
	}
	p.zr = zr
	return p, nil
}

func releaseZlibReader(p *pooledZlibReader) {
	p.br.Reset(nil)
	if _, ok := p.zr.(zlib.Resetter); ok {
		zlibReaderPool.Put(p)
	}
}

func putFrameBuf(bp *[]byte, buf []byte) {
	if cap(buf) <= maxPooledZlibBufCap {
		*bp = buf[:0]
		frameBufPool.Put(bp)
	} else if cap(*bp) <= maxPooledZlibBufCap {
		*bp = (*bp)[:0]
		frameBufPool.Put(bp)
	}
}

// Packet is a decoded frame: a packet ID plus its raw body bytes.
// The body excludes the ID and any length/compression prefixes.
type Packet struct {
	ID   int32
	Data []byte
}

// Body returns a Reader positioned at the start of the packet body.
func (p Packet) Body() *Reader { return NewReader(p.Data) }

// ReadPacket reads one frame from br.
//
// When threshold < 0 the uncompressed format is used:
//
//	VarInt length | VarInt packet ID | body
//
// When threshold >= 0 the compressed format is used:
//
//	VarInt packet length | VarInt data length | (zlib or raw) packet ID + body
//
// A data length of 0 means the payload is stored uncompressed (its
// uncompressed size was below the threshold).
func ReadPacket(br *bufio.Reader, threshold int32) (Packet, error) {
	length, _, err := ReadVarInt(br)
	if err != nil {
		return Packet{}, err
	}
	if length < 0 || int(length) > MaxPacketSize {
		return Packet{}, ErrPacketTooLarge
	}

	if threshold < 0 {
		frame, err := readExactChunked(br, int(length))
		if err != nil {
			return Packet{}, err
		}
		return parseIDBody(frame)
	}

	if int(length) <= initialFrameReadChunk {
		bp := frameBufPool.Get().(*[]byte)
		var frame []byte
		if cap(*bp) >= int(length) {
			frame = (*bp)[:length]
		} else {
			frame = make([]byte, length)
		}
		if _, err := io.ReadFull(br, frame); err != nil {
			putFrameBuf(bp, frame)
			return Packet{}, err
		}
		pkt, err := parseCompressed(frame, threshold, true)
		putFrameBuf(bp, frame)
		return pkt, err
	}

	frame, err := readExactChunked(br, int(length))
	if err != nil {
		return Packet{}, err
	}
	return parseCompressed(frame, threshold, false)
}

// parseCompressed handles a frame that begins with a Data Length VarInt.
// When copyUncompressed is true, frame aliases a pooled scratch buffer so any
// uncompressed body must be copied before returning.
func parseCompressed(frame []byte, threshold int32, copyUncompressed bool) (Packet, error) {
	r := Reader{buf: frame}
	dataLen, err := r.VarInt()
	if err != nil {
		return Packet{}, err
	}
	payload := frame[r.pos:]

	if dataLen == 0 {
		// Stored uncompressed.
		if len(payload) >= int(threshold) {
			return Packet{}, ErrBadCompression
		}
		pkt, err := parseIDBody(payload)
		if err != nil || !copyUncompressed {
			return pkt, err
		}
		if len(pkt.Data) == 0 {
			pkt.Data = []byte{}
			return pkt, nil
		}
		owned := make([]byte, len(pkt.Data))
		copy(owned, pkt.Data)
		pkt.Data = owned
		return pkt, nil
	}
	if dataLen < 0 || int(dataLen) > MaxPacketSize {
		return Packet{}, ErrPacketTooLarge
	}
	if dataLen < threshold {
		return Packet{}, ErrBadCompression
	}

	p, err := acquireZlibReader(payload)
	if err != nil {
		return Packet{}, err
	}
	if multistream, ok := p.zr.(interface{ Multistream(bool) }); ok {
		multistream.Multistream(false)
	}

	out, err := readExactChunked(io.LimitReader(p.zr, int64(dataLen)), int(dataLen))
	if err != nil {
		_ = p.zr.Close()
		releaseZlibReader(p)
		return Packet{}, err
	}
	if n, err := p.zr.Read(p.extra[:]); n != 0 || err != io.EOF {
		_ = p.zr.Close()
		releaseZlibReader(p)
		return Packet{}, ErrBadCompression
	}
	if err := p.zr.Close(); err != nil || p.br.Len() != 0 {
		releaseZlibReader(p)
		return Packet{}, ErrBadCompression
	}
	releaseZlibReader(p)
	return parseIDBody(out)
}

// parseIDBody splits a VarInt packet ID off the front of buf.
func parseIDBody(buf []byte) (Packet, error) {
	r := Reader{buf: buf}
	id, err := r.VarInt()
	if err != nil {
		return Packet{}, err
	}
	return Packet{ID: id, Data: buf[r.pos:]}, nil
}

// WritePacket writes one frame to w with the given ID and body, using the
// uncompressed format when threshold < 0 and the compressed format otherwise.
func WritePacket(w io.Writer, threshold int32, id int32, body []byte) error {
	bp := frameBufPool.Get().(*[]byte)
	orig, err := appendPacket((*bp)[:0], threshold, id, body)
	if err != nil {
		putFrameBuf(bp, *bp)
		return err
	}
	frame := orig
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if err != nil {
			putFrameBuf(bp, orig)
			return err
		}
		if n <= 0 || n > len(frame) {
			putFrameBuf(bp, orig)
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	putFrameBuf(bp, orig)
	return nil
}

// AppendPacket appends one fully-framed packet to dst and returns the result.
// The produced bytes are identical to what WritePacket would write, so callers
// may cache them and replay via a raw write.
func AppendPacket(dst []byte, threshold int32, id int32, body []byte) []byte {
	out, err := appendPacket(dst, threshold, id, body)
	if err != nil {
		panic(err)
	}
	return out
}

// AppendPacketErr appends one fully-framed packet to dst and returns any
// compression error instead of panicking.
func AppendPacketErr(dst []byte, threshold int32, id int32, body []byte) ([]byte, error) {
	return appendPacket(dst, threshold, id, body)
}

func appendPacket(dst []byte, threshold int32, id int32, body []byte) ([]byte, error) {
	if threshold < 0 {
		return appendUncompressed(dst, id, body), nil
	}
	return appendCompressed(dst, threshold, id, body)
}

func appendUncompressed(dst []byte, id int32, body []byte) []byte {
	total := VarIntLen(id) + len(body)
	dst = slices.Grow(dst, VarIntLen(int32(total))+total)
	dst = AppendVarInt(dst, int32(total))
	dst = AppendVarInt(dst, id)
	return append(dst, body...)
}

func writeZlibPayload(w io.Writer, id int32, body []byte) error {
	pw := zlibWriterPool.Get().(*pooledZlibWriter)
	zw := pw.zw
	zw.Reset(w)
	if _, err := zw.Write(AppendVarInt(pw.idBuf[:0], id)); err != nil {
		_ = zw.Close()
		zw.Reset(io.Discard)
		return err
	}
	if len(body) > 0 {
		if _, err := zw.Write(body); err != nil {
			_ = zw.Close()
			zw.Reset(io.Discard)
			return err
		}
	}
	if err := zw.Close(); err != nil {
		zw.Reset(io.Discard)
		return err
	}
	zw.Reset(io.Discard)
	zlibWriterPool.Put(pw)
	return nil
}

func appendCompressed(dst []byte, threshold int32, id int32, body []byte) ([]byte, error) {
	// raw = packet ID + body, the unit that compression applies to.
	rawLen := VarIntLen(id) + len(body)

	if rawLen >= int(threshold) {
		buf := zlibBufPool.Get().(*bytes.Buffer)
		buf.Reset()
		err := writeZlibPayload(buf, id, body)
		if err != nil {
			if buf.Cap() <= maxPooledZlibBufCap {
				buf.Reset()
				zlibBufPool.Put(buf)
			}
			return nil, err
		}
		// Data Length = uncompressed size, then the compressed bytes.
		dataLen := int32(rawLen)
		payloadLen := int32(VarIntLen(dataLen) + buf.Len())
		dst = slices.Grow(dst, VarIntLen(payloadLen)+int(payloadLen))
		dst = AppendVarInt(dst, payloadLen)
		dst = AppendVarInt(dst, dataLen)
		dst = append(dst, buf.Bytes()...)
		if buf.Cap() <= maxPooledZlibBufCap {
			buf.Reset()
			zlibBufPool.Put(buf)
		}
		return dst, nil
	}

	// Below threshold: Data Length = 0, raw stored verbatim.
	payloadLen := int32(1 + rawLen)
	dst = slices.Grow(dst, VarIntLen(payloadLen)+int(payloadLen))
	dst = AppendVarInt(dst, payloadLen)
	dst = append(dst, 0)
	dst = AppendVarInt(dst, id)
	return append(dst, body...), nil
}
