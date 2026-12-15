package world

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"sync"
)

// compress.go wraps compress/zlib for region-file chunk payloads. zlib is the
// default compression for Anvil .mca chunk records (compression type 2).
//
// A zlib.Writer carries roughly 800 KiB of compressor state and a zlib.Reader a
// 32 KiB window, so building one per chunk save or load dominated the cost of
// small chunks. Writers, readers and scratch buffers are therefore pooled. The
// pooled objects never escape: every function here returns a freshly allocated
// slice the caller owns, and a writer or reader that has seen an error is
// dropped instead of going back to the pool.
//
// Pooling does not change the bytes: zlib.Writer.Reset restores exactly the
// state of a new writer at the default level, so the output is identical to
// what zlib.NewWriter produced.

// maxPooledCodecBufCap caps the capacity of a scratch buffer returned to the
// pool, so one giant chunk (or a corrupt length field) does not pin memory for
// the process lifetime.
const maxPooledCodecBufCap = 256 * 1024

// maxChunkDecompressedBytes bounds zlib decompression of on-disk Anvil chunk,
// entity, and POI payloads to prevent zip-bomb memory exhaustion.
const maxChunkDecompressedBytes = 16 << 20 // 16 MiB

// ErrChunkPayloadTooLarge is returned when a compressed Anvil chunk payload
// expands beyond maxChunkDecompressedBytes (or an external .mcc exceeds its
// compressed size limit).
var ErrChunkPayloadTooLarge = errors.New("world: decompressed chunk payload exceeds maximum size")

// maxExternalCompressedBytes bounds the raw size read from an external
// c.<cx>.<cz>.mcc file before decompression to prevent memory exhaustion on
// corrupted or malicious files.
const maxExternalCompressedBytes = maxChunkDecompressedBytes + 64*1024

var (
	// codecBufPool holds scratch bytes.Buffers shared by the zlib and gzip
	// codecs, region record assembly, and region reads.
	codecBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

	// zlibWriterPool holds *zlib.Writer values attached to io.Discard.
	zlibWriterPool = sync.Pool{New: func() any { return zlib.NewWriter(io.Discard) }}

	// zlibReaderPool holds *pooledZlibReader values that have been closed and
	// are ready for Reset. It is not pre-populated: zlib.NewReader needs a
	// valid stream header to construct.
	zlibReaderPool sync.Pool
)

// pooledZlibReader pairs a reusable zlib reader with the bytes.Reader it reads
// from, so Reset does not allocate a new source each time.
type pooledZlibReader struct {
	zr io.ReadCloser
	br bytes.Reader
}

// acquireCodecBuf returns an empty scratch buffer from the pool.
func acquireCodecBuf() *bytes.Buffer {
	buf := codecBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

// releaseCodecBuf returns buf to the pool unless it grew past the cap, in
// which case it is left for the garbage collector.
func releaseCodecBuf(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > maxPooledCodecBufCap {
		return
	}
	buf.Reset()
	codecBufPool.Put(buf)
}

// zlibDeflateInto compresses src and appends the zlib stream to dst. On error
// dst may hold a partial stream and the caller must discard it.
func zlibDeflateInto(dst *bytes.Buffer, src []byte) error {
	w := zlibWriterPool.Get().(*zlib.Writer)
	w.Reset(dst)
	if _, err := w.Write(src); err != nil {
		// The writer is in an error state; drop it rather than pool it.
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// Detach from dst so the pool does not keep the caller's buffer alive.
	w.Reset(io.Discard)
	zlibWriterPool.Put(w)
	return nil
}

// zlibDeflate compresses src into a new byte slice.
func zlibDeflate(src []byte) ([]byte, error) {
	buf := acquireCodecBuf()
	defer releaseCodecBuf(buf)
	buf.Grow(len(src)/4 + 64)
	if err := zlibDeflateInto(buf, src); err != nil {
		return nil, err
	}
	return bytes.Clone(buf.Bytes()), nil
}

// zlibInflate decompresses src (a zlib stream). It returns an error if src is
// not a valid zlib payload. The returned slice is owned by the caller.
func zlibInflate(src []byte) ([]byte, error) {
	buf := acquireCodecBuf()
	defer releaseCodecBuf(buf)

	p, _ := zlibReaderPool.Get().(*pooledZlibReader)
	if p == nil {
		p = &pooledZlibReader{}
		p.br.Reset(src)
		zr, err := zlib.NewReader(&p.br)
		if err != nil {
			return nil, err
		}
		p.zr = zr
	} else {
		p.br.Reset(src)
		if err := p.zr.(zlib.Resetter).Reset(&p.br, nil); err != nil {
			// A failed Reset leaves the reader unusable; drop it.
			return nil, err
		}
	}

	// Pre-size to a typical NBT expansion so the common case does not regrow,
	// without letting a huge source ask for an unbounded up-front allocation.
	buf.Grow(min(len(src)*4, maxPooledCodecBufCap))
	lr := io.LimitReader(p.zr, maxChunkDecompressedBytes+1)
	n, err := buf.ReadFrom(lr)
	if err != nil {
		// Corrupt or truncated stream: do not return the reader to the pool.
		_ = p.zr.Close()
		return nil, err
	}
	if n > maxChunkDecompressedBytes {
		_ = p.zr.Close()
		return nil, ErrChunkPayloadTooLarge
	}
	if err := p.zr.Close(); err != nil {
		return nil, err
	}
	p.br.Reset(nil)
	zlibReaderPool.Put(p)
	return bytes.Clone(buf.Bytes()), nil
}

// gzipInflateInto decompresses a gzip stream directly into dst while enforcing
// maxChunkDecompressedBytes to defend against zip-bombs.
func gzipInflateInto(dst *bytes.Buffer, src []byte) error {
	gr, err := gzip.NewReader(bytes.NewReader(src))
	if err != nil {
		return err
	}
	wantCap := len(src) * 6
	if wantCap < 64*1024 {
		wantCap = 64 * 1024
	}
	if wantCap > maxPooledCodecBufCap {
		wantCap = maxPooledCodecBufCap
	}
	dst.Grow(wantCap)
	lr := io.LimitReader(gr, maxChunkDecompressedBytes+1)
	n, err := dst.ReadFrom(lr)
	if err != nil {
		_ = gr.Close()
		return err
	}
	if n > maxChunkDecompressedBytes {
		_ = gr.Close()
		return ErrChunkPayloadTooLarge
	}
	return gr.Close()
}
