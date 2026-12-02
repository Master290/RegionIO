package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"io"
	"sync"
)

const maxPooledZlibBufCap = 64 * 1024

var (
	zlibWriterPool = sync.Pool{
		New: func() any {
			return zlib.NewWriter(io.Discard)
		},
	}
	zlibBufPool = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
	zlibReaderPool sync.Pool
)

func acquireZlibReader(r *bytes.Reader) (io.ReadCloser, error) {
	if v := zlibReaderPool.Get(); v != nil {
		zr := v.(io.ReadCloser)
		if resetter, ok := zr.(zlib.Resetter); ok {
			if err := resetter.Reset(r, nil); err != nil {
				r.Reset(nil)
				zlibReaderPool.Put(zr)
				return nil, err
			}
			return zr, nil
		}
	}
	return zlib.NewReader(r)
}

func releaseZlibReader(zr io.ReadCloser, r *bytes.Reader) {
	if r != nil {
		r.Reset(nil)
	}
	if _, ok := zr.(zlib.Resetter); ok {
		zlibReaderPool.Put(zr)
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

	frame := make([]byte, length)
	if _, err := io.ReadFull(br, frame); err != nil {
		return Packet{}, err
	}

	if threshold < 0 {
		return parseIDBody(frame)
	}
	return parseCompressed(frame, threshold)
}

// parseCompressed handles a frame that begins with a Data Length VarInt.
func parseCompressed(frame []byte, threshold int32) (Packet, error) {
	r := NewReader(frame)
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
		return parseIDBody(payload)
	}
	if dataLen < 0 || int(dataLen) > MaxPacketSize {
		return Packet{}, ErrPacketTooLarge
	}
	if dataLen < threshold {
		return Packet{}, ErrBadCompression
	}

	compressed := bytes.NewReader(payload)
	zr, err := acquireZlibReader(compressed)
	if err != nil {
		return Packet{}, err
	}
	if multistream, ok := zr.(interface{ Multistream(bool) }); ok {
		multistream.Multistream(false)
	}

	out := make([]byte, dataLen)
	if _, err := io.ReadFull(zr, out); err != nil {
		_ = zr.Close()
		releaseZlibReader(zr, compressed)
		return Packet{}, err
	}
	var extra [1]byte
	if n, err := zr.Read(extra[:]); n != 0 || err != io.EOF {
		_ = zr.Close()
		releaseZlibReader(zr, compressed)
		return Packet{}, ErrBadCompression
	}
	if err := zr.Close(); err != nil || compressed.Len() != 0 {
		releaseZlibReader(zr, compressed)
		return Packet{}, ErrBadCompression
	}
	releaseZlibReader(zr, compressed)
	return parseIDBody(out)
}

// parseIDBody splits a VarInt packet ID off the front of buf.
func parseIDBody(buf []byte) (Packet, error) {
	r := NewReader(buf)
	id, err := r.VarInt()
	if err != nil {
		return Packet{}, err
	}
	return Packet{ID: id, Data: buf[r.pos:]}, nil
}

// WritePacket writes one frame to w with the given ID and body, using the
// uncompressed format when threshold < 0 and the compressed format otherwise.
func WritePacket(w io.Writer, threshold int32, id int32, body []byte) error {
	frame, err := appendPacket(nil, threshold, id, body)
	if err != nil {
		return err
	}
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
	dst = AppendVarInt(dst, int32(total))
	dst = AppendVarInt(dst, id)
	return append(dst, body...)
}

func writeZlibPayload(w io.Writer, id int32, body []byte) error {
	zw := zlibWriterPool.Get().(*zlib.Writer)
	zw.Reset(w)
	var idBuf [5]byte
	if _, err := zw.Write(AppendVarInt(idBuf[:0], id)); err != nil {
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
	zlibWriterPool.Put(zw)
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
	dst = AppendVarInt(dst, payloadLen)
	dst = AppendVarInt(dst, 0)
	dst = AppendVarInt(dst, id)
	return append(dst, body...), nil
}
