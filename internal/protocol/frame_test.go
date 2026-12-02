package protocol

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"sync"
	"testing"
)

func TestReadPacketCompressionThreshold(t *testing.T) {
	for _, tc := range []struct {
		name      string
		writeAt   int32
		readAt    int32
		wantError error
	}{
		{name: "compressed at threshold", writeAt: 4, readAt: 4},
		{name: "compressed below threshold", writeAt: 4, readAt: 9, wantError: ErrBadCompression},
		{name: "uncompressed below threshold", writeAt: 16, readAt: 16},
		{name: "uncompressed at threshold", writeAt: 16, readAt: 4, wantError: ErrBadCompression},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := AppendPacket(nil, tc.writeAt, 3, []byte("payload"))
			pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), tc.readAt)
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("ReadPacket error = %v, want %v", err, tc.wantError)
			}
			if tc.wantError == nil && (pkt.ID != 3 || string(pkt.Data) != "payload") {
				t.Fatalf("packet = id %d data %q", pkt.ID, pkt.Data)
			}
		})
	}
}

func TestReadPacketRejectsWrongDecompressedLength(t *testing.T) {
	frame := AppendPacket(nil, 1, 3, []byte("payload"))
	r := NewReader(frame)
	length, err := r.VarInt()
	if err != nil {
		t.Fatal(err)
	}
	payload := append([]byte(nil), frame[len(frame)-int(length):]...)
	payload[0]++
	bad := AppendVarInt(nil, int32(len(payload)))
	bad = append(bad, payload...)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(bad)), 1); err == nil {
		t.Fatal("accepted compressed payload shorter than its declared length")
	}
}

func TestReadPacketRejectsTrailingCompressedData(t *testing.T) {
	frame := AppendPacket(nil, 1, 3, []byte("payload"))
	r := NewReader(frame)
	length, err := r.VarInt()
	if err != nil {
		t.Fatal(err)
	}
	payload := append([]byte(nil), frame[len(frame)-int(length):]...)
	payload = append(payload, 0)
	bad := AppendVarInt(nil, int32(len(payload)))
	bad = append(bad, payload...)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(bad)), 1); !errors.Is(err, ErrBadCompression) {
		t.Fatalf("error = %v, want ErrBadCompression", err)
	}
}

type shortWriter struct{ buf bytes.Buffer }

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) > 2 {
		p = p[:2]
	}
	return w.buf.Write(p)
}

func TestWritePacketCompletesShortWrites(t *testing.T) {
	w := new(shortWriter)
	if err := WritePacket(w, -1, 7, []byte("body")); err != nil {
		t.Fatal(err)
	}
	pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(w.buf.Bytes())), -1)
	if err != nil {
		t.Fatal(err)
	}
	if pkt.ID != 7 || string(pkt.Data) != "body" {
		t.Fatalf("packet = id %d data %q", pkt.ID, pkt.Data)
	}
}

type zeroWriter struct{}

func (zeroWriter) Write([]byte) (int, error) { return 0, nil }

func TestWritePacketRejectsNoProgress(t *testing.T) {
	if err := WritePacket(zeroWriter{}, -1, 1, nil); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("error = %v, want io.ErrShortWrite", err)
	}
}

func TestAppendPacketPooledZlibWireCompatibilityAndConcurrency(t *testing.T) {
	payloads := [][]byte{
		[]byte("short-compressible-payload"),
		bytes.Repeat([]byte("regionio-chunk-data-"), 512),
		bytes.Repeat([]byte{0x00, 0x01, 0x7f, 0x80, 0xff}, 4096),
	}

	for _, body := range payloads {
		got, err := AppendPacketErr(nil, 8, 0x2c, body)
		if err != nil {
			t.Fatalf("AppendPacketErr: %v", err)
		}

		// Reference unpooled zlib framing.
		raw := AppendVarInt(nil, 0x2c)
		raw = append(raw, body...)
		var refBuf bytes.Buffer
		zw := zlib.NewWriter(&refBuf)
		if _, err := zw.Write(raw); err != nil {
			t.Fatalf("ref zw.Write: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("ref zw.Close: %v", err)
		}
		refPayload := AppendVarInt(nil, int32(len(raw)))
		refPayload = append(refPayload, refBuf.Bytes()...)
		want := AppendVarInt(nil, int32(len(refPayload)))
		want = append(want, refPayload...)

		if !bytes.Equal(got, want) {
			t.Fatalf("pooled compressed frame differs from reference (%d vs %d bytes)", len(got), len(want))
		}

		pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(got)), 8)
		if err != nil {
			t.Fatalf("ReadPacket: %v", err)
		}
		if pkt.ID != 0x2c || !bytes.Equal(pkt.Data, body) {
			t.Fatalf("decoded packet mismatch: id=%d len=%d", pkt.ID, len(pkt.Data))
		}
	}

	// Exercise concurrent pool usage under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			body := bytes.Repeat([]byte{byte(worker), 'A', 'B', 'C'}, 200)
			for i := 0; i < 20; i++ {
				frame, err := AppendPacketErr(nil, 16, int32(worker+1), body)
				if err != nil {
					t.Errorf("AppendPacketErr: %v", err)
					return
				}
				pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), 16)
				if err != nil {
					t.Errorf("ReadPacket: %v", err)
					return
				}
				if pkt.ID != int32(worker+1) || !bytes.Equal(pkt.Data, body) {
					t.Errorf("round-trip mismatch for worker %d", worker)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

type failAfterNWriter struct {
	allow int
	err   error
}

func (w *failAfterNWriter) Write(p []byte) (int, error) {
	if w.allow <= 0 {
		return 0, w.err
	}
	if len(p) <= w.allow {
		w.allow -= len(p)
		return len(p), nil
	}
	n := w.allow
	w.allow = 0
	return n, w.err
}

func TestWriteZlibPayloadPropagatesWriteAndCloseErrors(t *testing.T) {
	errBoom := errors.New("boom")

	// Immediate failure during Write (zlib header write).
	if err := writeZlibPayload(&failAfterNWriter{allow: 0, err: errBoom}, 5, []byte("hello")); !errors.Is(err, errBoom) {
		t.Fatalf("write failure error = %v, want %v", err, errBoom)
	}

	// Allow the 2-byte zlib header so zw.Write succeeds (buffered), then fail during zw.Close flush.
	if err := writeZlibPayload(&failAfterNWriter{allow: 2, err: errBoom}, 5, []byte("hello world")); !errors.Is(err, errBoom) {
		t.Fatalf("close failure error = %v, want %v", err, errBoom)
	}

	// Verify subsequent pooled compression still produces valid frames.
	frame := AppendPacket(nil, 4, 9, []byte("still-healthy-payload"))
	pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), 4)
	if err != nil || pkt.ID != 9 || string(pkt.Data) != "still-healthy-payload" {
		t.Fatalf("post-error round-trip = (%+v, %v)", pkt, err)
	}
}

func TestReadPacketPooledZlibReaderRecoversAfterInvalidStreams(t *testing.T) {
	// Warm the reader pool with a valid packet.
	validFrame := AppendPacket(nil, 4, 7, []byte("valid-compressed-payload"))
	if pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(validFrame)), 4); err != nil || pkt.ID != 7 {
		t.Fatalf("initial ReadPacket = (%+v, %v)", pkt, err)
	}

	// Feed a bogus zlib header frame to trigger Reset error on pooled reader.
	badPayload := AppendVarInt(nil, 10)
	badPayload = append(badPayload, 0x00, 0x00, 0x01, 0x02)
	badFrame := AppendVarInt(nil, int32(len(badPayload)))
	badFrame = append(badFrame, badPayload...)
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(badFrame)), 4); err == nil {
		t.Fatal("expected error for invalid zlib header")
	}

	// Pooled reader must still cleanly decode subsequent valid frames.
	pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(validFrame)), 4)
	if err != nil || pkt.ID != 7 || string(pkt.Data) != "valid-compressed-payload" {
		t.Fatalf("recovery ReadPacket = (%+v, %v)", pkt, err)
	}
}
