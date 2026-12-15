package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"runtime"
	"testing"
)

func measureAllocBytes(fn func()) uint64 {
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

func TestReadPacketLargeRoundTripChunked(t *testing.T) {
	sizes := []int{
		initialFrameReadChunk,
		initialFrameReadChunk + 1,
		64*1024 + 13,
		256*1024 + 7,
	}
	for _, sz := range sizes {
		body := make([]byte, sz)
		for i := range body {
			body[i] = byte((i*31 + 17) & 0xff)
		}
		for _, threshold := range []int32{-1, 256} {
			frame, err := AppendPacketErr(nil, threshold, 0x2c, body)
			if err != nil {
				t.Fatalf("AppendPacketErr(sz=%d, threshold=%d): %v", sz, threshold, err)
			}
			pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), threshold)
			if err != nil {
				t.Fatalf("ReadPacket(sz=%d, threshold=%d): %v", sz, threshold, err)
			}
			if pkt.ID != 0x2c || !bytes.Equal(pkt.Data, body) {
				t.Fatalf("round-trip mismatch for sz=%d threshold=%d (got id=%d len=%d)", sz, threshold, pkt.ID, len(pkt.Data))
			}
		}
	}
}

func TestReadPacketTruncated2MiBHeaderDoesNotAllocate2MiB(t *testing.T) {
	// 3-byte VarInt declaring MaxPacketSize (2 MiB) followed by immediate EOF.
	wire := AppendVarInt(nil, int32(MaxPacketSize))

	for _, threshold := range []int32{-1, 256} {
		var readErr error
		br := bufio.NewReaderSize(bytes.NewReader(wire), 64)
		allocs := measureAllocBytes(func() {
			_, readErr = ReadPacket(br, threshold)
		})
		if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			t.Fatalf("threshold=%d: err = %v, want EOF/UnexpectedEOF", threshold, readErr)
		}
		if allocs >= 128*1024 {
			t.Fatalf("threshold=%d: truncated 2 MiB header allocated %d bytes (want < 128 KiB)", threshold, allocs)
		}
	}
}

func TestReadPacketForgedCompressedDataLenDoesNotAllocate2MiB(t *testing.T) {
	// Build a valid zlib stream for only 16 bytes, but declare dataLen = MaxPacketSize (2 MiB).
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(AppendVarInt(nil, 7))
	_, _ = zw.Write([]byte("short-real-body!"))
	_ = zw.Close()

	inner := AppendVarInt(nil, int32(MaxPacketSize))
	inner = append(inner, zbuf.Bytes()...)
	wire := AppendVarInt(nil, int32(len(inner)))
	wire = append(wire, inner...)

	// Warm zlib reader pool so first-time flate reader init isn't counted.
	warm := AppendPacket(nil, 4, 1, []byte("warm-pool-payload"))
	_, _ = ReadPacket(bufio.NewReader(bytes.NewReader(warm)), 4)

	var readErr error
	br := bufio.NewReaderSize(bytes.NewReader(wire), 256)
	allocs := measureAllocBytes(func() {
		_, readErr = ReadPacket(br, 256)
	})
	if readErr == nil {
		t.Fatal("expected forged dataLen=2 MiB compressed packet to fail")
	}
	if allocs >= 128*1024 {
		t.Fatalf("forged compressed dataLen=2 MiB allocated %d bytes (want < 128 KiB)", allocs)
	}
}

func TestReadPacketCompressedZipBombRejected(t *testing.T) {
	// Stream decompresses to 40 KiB, but declares dataLen = 32 KiB.
	realRaw := AppendVarInt(nil, 0x10)
	realRaw = append(realRaw, bytes.Repeat([]byte{'A'}, 40*1024)...)

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(realRaw)
	_ = zw.Close()

	declared := int32(32 * 1024)
	inner := AppendVarInt(nil, declared)
	inner = append(inner, zbuf.Bytes()...)
	wire := AppendVarInt(nil, int32(len(inner)))
	wire = append(wire, inner...)

	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(wire)), 256); !errors.Is(err, ErrBadCompression) {
		t.Fatalf("oversized decompressed stream err = %v, want ErrBadCompression", err)
	}
}
