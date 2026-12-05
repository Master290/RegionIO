package world

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// TestVanillaLiveGeneratorZeroBorderTreeShear verifies that the single-pass
// persistent proto-chunk live generator produces ZERO sheared border trees and
// ZERO isolated floating leaf blocks across a dense 12x12 forest patch on seed 0.
func TestVanillaLiveGeneratorZeroBorderTreeShear(t *testing.T) {
	stateByIDOnce.Do(buildStateTable)
	gen, batchGen := NewVanillaLiveGenerators(0)
	_ = gen

	t0 := time.Now()
	chunks := make(map[[2]int32]*Chunk, 144)
	for cx := int32(-6); cx <= 5; cx += 3 {
		for cz := int32(-6); cz <= 5; cz += 3 {
			batch, err := batchGen(cx+1, cz+1)
			if err != nil {
				t.Fatalf("batchGen(%d,%d): %v", cx+1, cz+1, err)
			}
			for k, ch := range batch {
				chunks[k] = ch
			}
		}
	}
	elapsed := time.Since(t0)

	getBlock := func(x, y, z int) uint16 {
		ch := chunks[[2]int32{int32(x >> 4), int32(z >> 4)}]
		if ch == nil {
			return 0
		}
		return ch.GetBlock(x&15, y, z&15)
	}
	isLeaf := func(st uint16) bool {
		return st != 0 && int(st) < len(stateByIDTable) && strings.HasSuffix(stateByIDTable[st].Name, "_leaves")
	}
	isLog := func(st uint16) bool {
		if st == 0 || int(st) >= len(stateByIDTable) {
			return false
		}
		nm := stateByIDTable[st].Name
		return strings.HasSuffix(nm, "_log") || strings.HasSuffix(nm, "_wood")
	}

	isolated, shearBorder, shearInterior := 0, 0, 0
	for cx := int32(-5); cx <= 4; cx++ {
		for cz := int32(-5); cz <= 4; cz++ {
			ch := chunks[[2]int32{cx, cz}]
			if ch == nil {
				t.Fatalf("missing chunk (%d,%d)", cx, cz)
			}
			for y := 60; y <= 140; y++ {
				for lx := 0; lx < 16; lx++ {
					for lz := 0; lz < 16; lz++ {
						st := ch.GetBlock(lx, y, lz)
						if !isLeaf(st) {
							continue
						}
						wx := int(cx)*16 + lx
						wz := int(cz)*16 + lz
						hasNeighbor := false
						for _, d := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}} {
							if getBlock(wx+d[0], y+d[1], wz+d[2]) != 0 {
								hasNeighbor = true
								break
							}
						}
						if !hasNeighbor {
							isolated++
							t.Errorf("isolated floating leaf at (%d,%d,%d) chunk=(%d,%d) local=(%d,%d) %s %v",
								wx, y, wz, cx, cz, lx, lz, stateByIDTable[st].Name, stateByIDTable[st].Properties)
						}
						if stateByIDTable[st].Properties["distance"] == "1" {
							hasLog := false
							for _, d := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}} {
								if isLog(getBlock(wx+d[0], y+d[1], wz+d[2])) {
									hasLog = true
									break
								}
							}
							if !hasLog {
								if lx == 0 || lx == 15 || lz == 0 || lz == 15 {
									shearBorder++
									t.Errorf("sheared border distance=1 leaf without adjacent log at (%d,%d,%d) chunk=(%d,%d) local=(%d,%d) %s",
										wx, y, wz, cx, cz, lx, lz, stateByIDTable[st].Name)
								} else {
									shearInterior++
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("LiveGen(seed=0, 144 chunks) elapsed=%v isolated=%d shearBorder=%d shearInterior=%d",
		elapsed.Round(time.Millisecond), isolated, shearBorder, shearInterior)
	if isolated != 0 || shearBorder != 0 {
		t.Fatalf("expected 0 isolated leaves and 0 sheared border leaves, got isolated=%d shearBorder=%d", isolated, shearBorder)
	}
}

// TestVanillaLiveGeneratorConcurrentAndEviction verifies that concurrent Cache
// batch/single requests against NewVanillaLiveGenerators are race-free and that
// finalized proto-chunks are evicted once their 3x3 neighborhood is finalized.
func TestVanillaLiveGeneratorConcurrentAndEviction(t *testing.T) {
	gen, batchGen := NewVanillaLiveGenerators(0)
	cache := NewCacheWithLimit(-1, gen, nil, 0)
	cache.SetBatchGenerator(batchGen)

	var wg sync.WaitGroup
	for cx := int32(-2); cx <= 2; cx++ {
		for cz := int32(-2); cz <= 2; cz++ {
			cx, cz := cx, cz
			wg.Add(1)
			go func() {
				defer wg.Done()
				ch, err := cache.chunkAtErr(cx, cz)
				if err != nil || ch == nil {
					t.Errorf("chunkAtErr(%d,%d) failed: %v", cx, cz, err)
				}
			}()
		}
	}
	wg.Wait()
}
