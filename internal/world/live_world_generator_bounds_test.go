package world

import (
	"container/list"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestLiveWorldGeneratorStress2100ChunksBoundedMemory exercises all bounded
// caches, frontier eviction, compact finalized region-bitset, and halo lock
// table cleanup across 2,100+ chunks of straight-line exploration, plus a real
// multi-chunk live linear flight with tight eviction caps.
func TestLiveWorldGeneratorStress2100ChunksBoundedMemory(t *testing.T) {
	// Part 1: High-volume 2,100-chunk linear flight across all internal tables.
	const (
		totalChunks     = 2100
		maxProto        = 64
		maxStageFlags   = 128
		maxStructStarts = 256
		maxOceanRuins   = 128
	)

	g := &liveWorldGenerator{
		structStarts:  newLiveStructStartsCache(maxStructStarts),
		halo:          newLiveHaloLock(),
		maxProto:      maxProto,
		proto:         make(map[[2]int32]*liveProtoChunk, maxProto),
		protoOrder:    list.New(),
		structDone:    newFlagLRU(maxStageFlags),
		decorated:     newFlagLRU(maxStageFlags),
		portalsPlaced: newFlagLRU(maxStageFlags),
		oceanRuins:    newOceanRuinLRU(maxOceanRuins),
		finalized:     newFinalizedRegionBitset(defaultLiveMaxFinalizedRegion),
	}

	for cx := int32(0); cx < totalChunks; cx++ {
		minX, maxX := cx-liveHaloRadius, cx+liveHaloRadius
		minZ, maxZ := -int32(liveHaloRadius), int32(liveHaloRadius)
		unlock := g.halo.lockBox(minX, maxX, minZ, maxZ)
		unpin := g.registerActiveBox(minX, maxX, minZ, maxZ)

		// Touch structure starts cache (singleflight + LRU).
		_, err := g.structStarts.get([2]int32{cx, 0}, func(sx, sz int32) (*liveChunkStructureStarts, error) {
			return &liveChunkStructureStarts{}, nil
		})
		if err != nil {
			t.Fatalf("structStarts.get(%d,0): %v", cx, err)
		}

		// Populate 3x3 proto & stage flags around (cx, 0), finalize (cx, 0), evict.
		g.stateMu.Lock()
		for dx := int32(-1); dx <= 1; dx++ {
			for dz := int32(-1); dz <= 1; dz++ {
				k := [2]int32{cx + dx, dz}
				if _, ok := g.proto[k]; !ok {
					p := &liveProtoChunk{key: k}
					p.elem = g.protoOrder.PushFront(p)
					g.proto[k] = p
				} else {
					g.protoOrder.MoveToFront(g.proto[k].elem)
				}
				g.structDone.set(k, g.isPinnedLocked)
				g.decorated.set(k, g.isPinnedLocked)
				g.portalsPlaced.set(k, g.isPinnedLocked)
				g.oceanRuins.set(k, nil, g.isPinnedLocked)
			}
		}
		g.finalized.set(cx, 0)
		for px := cx - 1; px <= cx+1; px++ {
			for pz := int32(-1); pz <= 1; pz++ {
				g.maybeEvictProtoLocked(px, pz)
			}
		}
		g.evictColdFrontierLocked()
		g.stateMu.Unlock()

		unpin()
		unlock()
	}

	if got := g.structStarts.len(); got > maxStructStarts {
		t.Fatalf("structStarts len = %d, want <= %d", got, maxStructStarts)
	}
	if got := g.oceanRuins.len(); got > maxOceanRuins {
		t.Fatalf("oceanRuins len = %d, want <= %d", got, maxOceanRuins)
	}
	if got := len(g.proto); got > maxProto {
		t.Fatalf("proto len = %d, want <= %d", got, maxProto)
	}
	if got := g.structDone.len(); got > maxStageFlags {
		t.Fatalf("structDone len = %d, want <= %d", got, maxStageFlags)
	}
	if got := g.decorated.len(); got > maxStageFlags {
		t.Fatalf("decorated len = %d, want <= %d", got, maxStageFlags)
	}
	if got := g.portalsPlaced.len(); got > maxStageFlags {
		t.Fatalf("portalsPlaced len = %d, want <= %d", got, maxStageFlags)
	}
	// 2100 chunks along X spans ceil(2100/32) = 66 regions (~8.4 KiB total bitset).
	if regions := g.finalized.regionCount(); regions != 66 {
		t.Fatalf("finalized region bitset count = %d, want 66", regions)
	}
	for _, probe := range []int32{0, 511, 1024, 2099} {
		if !g.finalized.has(probe, 0) {
			t.Fatalf("finalized bitset missing chunk (%d,0)", probe)
		}
	}
	if g.finalized.has(totalChunks, 0) {
		t.Fatalf("finalized bitset falsely reports (%d,0)", totalChunks)
	}
	g.halo.mu.Lock()
	leakedCells := len(g.halo.cells)
	g.halo.mu.Unlock()
	if leakedCells != 0 {
		t.Fatalf("halo lock table leaked %d cells after unlock", leakedCells)
	}

	// Part 2: Real Overworld linear flight with tight eviction caps to verify
	// end-to-end generation + eviction + re-request fallback works cleanly.
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(12345)
	realGen := newLiveWorldGenerator(12345, od, fluidPicker, veins, carver, newGenWorkerPool(2))
	realGen.maxProto = 36
	realGen.structStarts = newLiveStructStartsCache(512)
	realGen.oceanRuins = newOceanRuinLRU(64)
	realGen.structDone = newFlagLRU(64)
	realGen.decorated = newFlagLRU(64)
	realGen.portalsPlaced = newFlagLRU(64)

	for cx := int32(0); cx < 18; cx++ {
		ch, err := realGen.generateOne(cx, 0)
		if err != nil {
			t.Fatalf("realGen.generateOne(%d,0): %v", cx, err)
		}
		if ch == nil || ch.X != cx || ch.Z != 0 {
			t.Fatalf("realGen.generateOne(%d,0) returned invalid chunk %v", cx, ch)
		}
	}
	if got := len(realGen.proto); got > 36 {
		t.Fatalf("real linear flight proto len = %d, want <= 36", got)
	}
	if got := realGen.structStarts.len(); got > 512 {
		t.Fatalf("real linear flight structStarts len = %d, want <= 512", got)
	}
	// Re-requesting an already-finalized and evicted chunk (0,0) must fall back cleanly.
	reChunk, err := realGen.generateOne(0, 0)
	if err != nil || reChunk == nil {
		t.Fatalf("re-request evicted chunk (0,0): chunk=%v err=%v", reChunk, err)
	}
}

// TestLiveWorldGeneratorDisjointHaloParallelismAndSingleflight verifies:
//  1. Disjoint halo boxes acquire locks simultaneously (true parallelism).
//  2. Overlapping + disjoint concurrent lockBox calls never deadlock.
//  3. liveStructStartsCache coalesces concurrent misses for the same key into
//     a single build execution (singleflight).
//  4. Real concurrent liveWorldGenerator requests on disjoint regions run
//     without races and match sequential generation.
func TestLiveWorldGeneratorDisjointHaloParallelismAndSingleflight(t *testing.T) {
	// 1. Prove disjoint halo boxes run concurrently via a two-goroutine barrier.
	halo := newLiveHaloLock()
	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	done := make(chan struct{}, 2)

	go func() {
		unlock := halo.lockBox(-4, 4, -4, 4)
		close(enteredA)
		select {
		case <-enteredB:
		case <-time.After(2 * time.Second):
			t.Errorf("disjoint halo lock B was blocked by halo lock A")
		}
		unlock()
		done <- struct{}{}
	}()
	go func() {
		unlock := halo.lockBox(28, 36, -4, 4)
		close(enteredB)
		select {
		case <-enteredA:
		case <-time.After(2 * time.Second):
			t.Errorf("disjoint halo lock A was blocked by halo lock B")
		}
		unlock()
		done <- struct{}{}
	}()
	<-done
	<-done

	// 2. Overlapping concurrent halo lock stress (must never deadlock).
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				cx := int32((g + i) % 6)
				cz := int32((g*3 + i) % 6)
				unlock := halo.lockBox(cx-4, cx+4, cz-4, cz+4)
				unlock()
			}
		}()
	}
	wg.Wait()

	halo.mu.Lock()
	if len(halo.cells) != 0 {
		t.Fatalf("halo lock table still has %d entries after stress", len(halo.cells))
	}
	halo.mu.Unlock()

	// 3. Singleflight verification for liveStructStartsCache.
	sc := newLiveStructStartsCache(64)
	var builds atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	var swg sync.WaitGroup
	for i := 0; i < 8; i++ {
		swg.Add(1)
		go func() {
			defer swg.Done()
			st, err := sc.get([2]int32{5, 7}, func(sx, sz int32) (*liveChunkStructureStarts, error) {
				if builds.Add(1) == 1 {
					started <- struct{}{}
				}
				<-gate
				return &liveChunkStructureStarts{}, nil
			})
			if err != nil || st == nil {
				t.Errorf("structStarts.get failed: st=%v err=%v", st, err)
			}
		}()
	}
	<-started
	time.Sleep(15 * time.Millisecond)
	close(gate)
	swg.Wait()
	if got := builds.Load(); got != 1 {
		t.Fatalf("singleflight structStarts executed %d builds, want 1", got)
	}

	// 4. Real concurrent disjoint generation produces identical chunks to sequential.
	genSeq, _ := NewVanillaLiveGeneratorsWithOptions(12345, GeneratorOptions{Workers: 1})
	wantA := genSeq(0, 0)
	wantB := genSeq(32, 0)

	genPar, _ := NewVanillaLiveGeneratorsWithOptions(12345, GeneratorOptions{Workers: 2})
	var gotA, gotB *Chunk
	var pwg sync.WaitGroup
	pwg.Add(2)
	go func() {
		defer pwg.Done()
		gotA = genPar(0, 0)
	}()
	go func() {
		defer pwg.Done()
		gotB = genPar(32, 0)
	}()
	pwg.Wait()

	if !chunksBlocksEqual(gotA, wantA) {
		t.Fatalf("concurrent disjoint chunk (0,0) differs from sequential")
	}
	if !chunksBlocksEqual(gotB, wantB) {
		t.Fatalf("concurrent disjoint chunk (32,0) differs from sequential")
	}
}
