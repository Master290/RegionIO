package world

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

// TestMultiSeedFilteredBatchGeneratorIsolation verifies that multiple live and
// region generator instances with distinct seeds and per-instance worker counts
// never share or overwrite each other's filtered batch callbacks or worker
// limits when used concurrently via independent Cache instances.
func TestMultiSeedFilteredBatchGeneratorIsolation(t *testing.T) {
	const (
		seedA int64 = 12345
		seedB int64 = 98765
	)

	globalBefore := GeneratorWorkers()

	// Reference batch chunks for each seed (same 3x3 batch pipeline as Cache).
	_, refBatchGenA := NewVanillaLiveGenerators(seedA)
	_, refBatchGenB := NewVanillaLiveGenerators(seedB)
	refBatchA, err := refBatchGenA(0, 0)
	if err != nil {
		t.Fatalf("refBatchGenA(0,0): %v", err)
	}
	refBatchB, err := refBatchGenB(0, 0)
	if err != nil {
		t.Fatalf("refBatchGenB(0,0): %v", err)
	}
	refA := refBatchA[[2]int32{0, 0}]
	refB := refBatchB[[2]int32{0, 0}]

	if chunksBlocksEqual(refA, refB) {
		t.Fatalf("test seeds %d and %d unexpectedly produced identical chunk (0,0)", seedA, seedB)
	}

	// Build two live caches sequentially before triggering any load so a global
	// function-pointer map would have overwritten cacheA's callback with cacheB's.
	genA, filteredA := NewVanillaLiveGeneratorsWithOptions(seedA, GeneratorOptions{Workers: 1})
	genB, filteredB := NewVanillaLiveGeneratorsWithOptions(seedB, GeneratorOptions{Workers: 3})

	var callsA, callsB atomic.Int32
	wrappedA := FilteredBatchGenerator(func(tx, tz int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
		callsA.Add(1)
		return filteredA(tx, tz, include)
	})
	wrappedB := FilteredBatchGenerator(func(tx, tz int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
		callsB.Add(1)
		return filteredB(tx, tz, include)
	})

	cacheA := NewCacheWithLimit(-1, genA, nil, 0)
	cacheA.SetFrameWorkers(1)
	cacheA.SetFilteredBatchGenerator(wrappedA)
	defer cacheA.Close()

	cacheB := NewCacheWithLimit(-1, genB, nil, 0)
	cacheB.SetFrameWorkers(4)
	cacheB.SetFilteredBatchGenerator(wrappedB)
	defer cacheB.Close()

	if got := GeneratorWorkers(); got != globalBefore {
		t.Fatalf("global GeneratorWorkers mutated: got %d, want %d", got, globalBefore)
	}
	if got := cacheA.FrameWorkers(); got != 2 {
		t.Fatalf("cacheA.FrameWorkers() = %d, want 2 (clamped min)", got)
	}
	if got := cacheB.FrameWorkers(); got != 4 {
		t.Fatalf("cacheB.FrameWorkers() = %d, want 4", got)
	}

	// Concurrently load chunk (0,0) on both caches under -race.
	var (
		wg          sync.WaitGroup
		errA, errB  error
		chA, chB    *Chunk
		ctx         = context.Background()
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if errA = cacheA.PreloadErrContext(ctx, 0, 0); errA == nil {
			chA, errA = cacheA.chunkAtErr(0, 0)
		}
	}()
	go func() {
		defer wg.Done()
		if errB = cacheB.PreloadErrContext(ctx, 0, 0); errB == nil {
			chB, errB = cacheB.chunkAtErr(0, 0)
		}
	}()
	wg.Wait()

	if errA != nil {
		t.Fatalf("cacheA load (0,0): %v", errA)
	}
	if errB != nil {
		t.Fatalf("cacheB load (0,0): %v", errB)
	}
	if callsA.Load() == 0 || callsB.Load() == 0 {
		t.Fatalf("expected both filtered batch generators to be invoked, got callsA=%d callsB=%d", callsA.Load(), callsB.Load())
	}
	if !chunksBlocksEqual(chA, refA) {
		t.Fatalf("cacheA (seed %d) did not match reference seed A terrain (possible cross-seed overwrite)", seedA)
	}
	if !chunksBlocksEqual(chB, refB) {
		t.Fatalf("cacheB (seed %d) did not match reference seed B terrain (possible cross-seed overwrite)", seedB)
	}

	// Also verify NewVanillaRegionGeneratorsWithOptions isolation across two seeds.
	rGenA, rFilteredA := NewVanillaRegionGeneratorsWithOptions(seedA, GeneratorOptions{Workers: 1})
	rGenB, rFilteredB := NewVanillaRegionGeneratorsWithOptions(seedB, GeneratorOptions{Workers: 2})
	rCacheA := NewCacheWithLimit(-1, rGenA, nil, 0)
	rCacheA.SetFilteredBatchGenerator(rFilteredA)
	defer rCacheA.Close()
	rCacheB := NewCacheWithLimit(-1, rGenB, nil, 0)
	rCacheB.SetFilteredBatchGenerator(rFilteredB)
	defer rCacheB.Close()

	var rChA, rChB *Chunk
	var rErrA, rErrB error
	wg.Add(2)
	go func() {
		defer wg.Done()
		rChA, rErrA = rCacheA.chunkAtErr(0, 0)
	}()
	go func() {
		defer wg.Done()
		rChB, rErrB = rCacheB.chunkAtErr(0, 0)
	}()
	wg.Wait()
	if rErrA != nil || rErrB != nil {
		t.Fatalf("region caches failed: errA=%v errB=%v", rErrA, rErrB)
	}
	if chunksBlocksEqual(rChA, rChB) {
		t.Fatalf("region caches for distinct seeds %d and %d produced identical chunks", seedA, seedB)
	}
}

func chunksBlocksEqual(a, b *Chunk) bool {
	if a == nil || b == nil {
		return a == b
	}
	for y := MinY; y < MinY+WorldHeight; y++ {
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				if a.GetBlock(x, y, z) != b.GetBlock(x, y, z) {
					return false
				}
			}
		}
	}
	return true
}
