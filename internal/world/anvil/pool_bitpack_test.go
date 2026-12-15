package anvil

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/nbt"
)

func TestRegionIndexAndParseFileName(t *testing.T) {
	cases := []struct {
		cx, cz         int32
		rx, rz, lx, lz int
	}{
		{0, 0, 0, 0, 0, 0},
		{31, 31, 0, 0, 31, 31},
		{32, -1, 1, -1, 0, 31},
		{-1, -32, -1, -1, 31, 0},
		{-33, -33, -2, -2, 31, 31},
	}
	for _, tc := range cases {
		rx, rz, lx, lz := RegionIndex(tc.cx, tc.cz)
		if rx != tc.rx || rz != tc.rz || lx != tc.lx || lz != tc.lz {
			t.Errorf("RegionIndex(%d,%d) = (%d,%d,%d,%d), want (%d,%d,%d,%d)",
				tc.cx, tc.cz, rx, rz, lx, lz, tc.rx, tc.rz, tc.lx, tc.lz)
		}
	}

	if rx, rz, ok := ParseRegionFileName("r.-3.12.mca"); !ok || rx != -3 || rz != 12 {
		t.Fatalf("ParseRegionFileName valid failed: (%d,%d,%v)", rx, rz, ok)
	}
	for _, bad := range []string{"r.0.mca", "r.0.1.2.mca", "r.a.0.mca", "c.0.0.mcc", "region.0.0.mca"} {
		if _, _, ok := ParseRegionFileName(bad); ok {
			t.Errorf("ParseRegionFileName(%q) = ok, want false", bad)
		}
	}
}

func TestRegionPoolLRUPinningEvictionAndCloseOwnerRace(t *testing.T) {
	dir := t.TempDir()
	var inserts, evicts atomic.Int32
	pool := NewRegionPool(4, RegionPoolHooks{
		OnInsert: func(RegionPoolKey, *RegionFile) { inserts.Add(1) },
		OnEvict:  func(RegionPoolKey, *RegionFile) { evicts.Add(1) },
	})
	pool.SetSyncWrites(false)
	if pool.SyncWrites() {
		t.Fatalf("SyncWrites = true, want false")
	}

	ownerA := new(int)
	ownerB := new(int)

	// Concurrently open/write/read 12 regions across 2 owners with FD cap = 4.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner := ownerA
			if g%2 == 1 {
				owner = ownerB
			}
			for r := 0; r < 6; r++ {
				key := RegionPoolKey{Owner: owner, Kind: RegionKindChunk, RX: r, RZ: g % 2}
				rf, release := pool.GetPinned(key)
				if rf == nil {
					opened, err := OpenRegion(dir, key.RX, key.RZ)
					if err != nil {
						t.Errorf("OpenRegion(%d,%d): %v", key.RX, key.RZ, err)
						return
					}
					opened.SetSyncWrites(pool.SyncWrites())
					rf, release = pool.InsertOrGetPinned(key, opened)
				}
				payload := []byte(fmt.Sprintf("owner=%d,r=%d,g=%d", g%2, r, g))
				if err := rf.WriteChunk(g, r, payload); err != nil {
					t.Errorf("WriteChunk: %v", err)
				}
				got, err := rf.ReadChunk(g, r)
				if err != nil || !bytes.Equal(got, payload) {
					t.Errorf("ReadChunk mismatch: err=%v got=%q want=%q", err, got, payload)
				}
				release()
			}
		}()
	}
	wg.Wait()

	if err := pool.SyncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if n := pool.OpenCount(); n > 4 {
		t.Fatalf("OpenCount = %d after concurrent burst, want <= 4", n)
	}

	// Pin an entry on ownerA, close ownerA, ensure it closes cleanly on release
	// while ownerB's entries remain unaffected.
	keyA := RegionPoolKey{Owner: ownerA, Kind: RegionKindChunk, RX: 0, RZ: 0}
	rfA, relA := pool.GetPinned(keyA)
	if rfA == nil {
		opened, err := OpenRegion(dir, 0, 0)
		if err != nil {
			t.Fatalf("OpenRegion(0,0): %v", err)
		}
		rfA, relA = pool.InsertOrGetPinned(keyA, opened)
	}
	keyB := RegionPoolKey{Owner: ownerB, Kind: RegionKindChunk, RX: 0, RZ: 1}
	rfB, relB := pool.GetPinned(keyB)
	if rfB == nil {
		opened, err := OpenRegion(dir, 0, 1)
		if err != nil {
			t.Fatalf("OpenRegion(0,1): %v", err)
		}
		rfB, relB = pool.InsertOrGetPinned(keyB, opened)
	}
	relB()

	if err := pool.CloseOwner(ownerA); err != nil {
		t.Fatalf("CloseOwner(ownerA): %v", err)
	}
	// Pinned rfA is still usable until released.
	if _, err := rfA.ReadChunk(0, 0); err != nil {
		t.Fatalf("pinned rfA failed read before release: %v", err)
	}
	relA()

	// ownerB must still be cached in pool.
	gotB, relB2 := pool.GetPinned(keyB)
	if gotB == nil {
		t.Fatalf("ownerB entry vanished after CloseOwner(ownerA)")
	}
	relB2()

	if err := pool.CloseOwner(ownerB); err != nil {
		t.Fatalf("CloseOwner(ownerB): %v", err)
	}
	if n := pool.OpenCount(); n != 0 {
		t.Fatalf("OpenCount after closing both owners = %d, want 0", n)
	}
	if inserts.Load() == 0 || evicts.Load() == 0 {
		t.Fatalf("expected non-zero pool hooks: inserts=%d evicts=%d", inserts.Load(), evicts.Load())
	}
}

func TestBitpackRoundTripsAndValidation(t *testing.T) {
	if got := BlockStorageBits(1); got != 0 {
		t.Fatalf("BlockStorageBits(1) = %d, want 0", got)
	}
	if got := BlockStorageBits(2); got != 4 {
		t.Fatalf("BlockStorageBits(2) = %d, want 4", got)
	}
	if got := BlockStorageBits(17); got != 5 {
		t.Fatalf("BlockStorageBits(17) = %d, want 5", got)
	}
	if got := BiomeStorageBits(2); got != 1 {
		t.Fatalf("BiomeStorageBits(2) = %d, want 1", got)
	}

	// Heightmap 256 -> 37 longs BE parity check.
	var h [256]uint16
	for i := range h {
		h[i] = uint16((i*17 + 5) & 0x1FF)
	}
	longs := PackHeightmapLongs(&h)
	if len(longs) != 37 {
		t.Fatalf("PackHeightmapLongs len = %d, want 37", len(longs))
	}
	be := AppendHeightmapLongsBE(nil, &h)
	if len(be) != 4+37*8 {
		t.Fatalf("AppendHeightmapLongsBE len = %d, want %d", len(be), 4+37*8)
	}
	for i, l := range longs {
		got := int64(binary.BigEndian.Uint64(be[4+i*8 : 4+(i+1)*8]))
		if got != l {
			t.Fatalf("heightmap long %d: BE=%x want=%x", i, got, l)
		}
	}

	// Block/biome palette pack + unpack across fast paths (4,5,6,8) and generic (1,7,9).
	for _, bw := range []int{1, 4, 5, 6, 7, 8, 9} {
		palLen := 1 << bw
		ids := make([]uint16, palLen)
		for i := range ids {
			ids[i] = uint16(i + 100)
		}
		const n = 4096
		indices := make([]uint16, n)
		for i := range indices {
			indices[i] = uint16((i*31 + bw) % palLen)
		}
		packed := PackMapped(indices, bw)
		if err := ValidatePackedData(n, bw, packed); err != nil {
			t.Fatalf("bits=%d ValidatePackedData: %v", bw, err)
		}
		dst := make([]uint16, n)
		if err := UnpackIndices(dst, ids, packed, bw); err != nil {
			t.Fatalf("bits=%d UnpackIndices: %v", bw, err)
		}
		beBytes := AppendPackedLongsBE(nil, indices, bw)
		dstBE := make([]uint16, n)
		if err := UnpackIndicesBytes(dstBE, ids, beBytes[4:], bw); err != nil {
			t.Fatalf("bits=%d UnpackIndicesBytes: %v", bw, err)
		}
		for i := 0; i < n; i++ {
			want := ids[indices[i]]
			if dst[i] != want || dstBE[i] != want {
				t.Fatalf("bits=%d i=%d: dst=%d dstBE=%d want=%d", bw, i, dst[i], dstBE[i], want)
			}
		}
	}

	// Out-of-range palette index must fail cleanly.
	bad := nbt.LongArray{0xF} // index 15 with palette len 2
	if err := UnpackIndices(make([]uint16, 16), []uint16{1, 2}, bad, 4); err == nil {
		t.Fatalf("expected error on out-of-range palette index")
	}
}
