package world

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
)

func newWarmedBenchCache(maxChunks int, chunkRadius int32) *Cache {
	var c *Cache
	if maxChunks > 0 {
		c = NewCacheWithLimit(-1, GenerateFlat, nil, maxChunks)
	} else {
		c = NewCache(-1, GenerateFlat)
	}
	for cx := -chunkRadius; cx <= chunkRadius; cx++ {
		for cz := -chunkRadius; cz <= chunkRadius; cz++ {
			_ = c.GetBlock(int(cx)<<4, FlatSurfaceY, int(cz)<<4)
		}
	}
	return c
}

func BenchmarkCacheGetBlockSerial(b *testing.B) {
	for _, tc := range []struct {
		name      string
		maxChunks int
	}{
		{name: "Unbounded", maxChunks: 0},
		{name: "Bounded", maxChunks: 256},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := newWarmedBenchCache(tc.maxChunks, 0)
			b.ReportAllocs()
			b.ResetTimer()
			var sink uint16
			for i := 0; i < b.N; i++ {
				sink ^= c.GetBlock(i&15, FlatSurfaceY, (i>>4)&15)
			}
			if sink == 0xFFFF {
				b.Fatal("unreachable")
			}
		})
	}
}

func BenchmarkCacheGetBlockParallel(b *testing.B) {
	for _, tc := range []struct {
		name      string
		maxChunks int
	}{
		{name: "Unbounded", maxChunks: 0},
		{name: "Bounded", maxChunks: 256},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := newWarmedBenchCache(tc.maxChunks, 0)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				var sink uint16
				i := 0
				for pb.Next() {
					sink ^= c.GetBlock(i&15, FlatSurfaceY, (i>>4)&15)
					i++
				}
				if sink == 0xFFFF {
					b.Fatal("unreachable")
				}
			})
		})
	}
}

func BenchmarkCacheGetBlockAcrossChunksSerial(b *testing.B) {
	for _, tc := range []struct {
		name      string
		maxChunks int
	}{
		{name: "Unbounded", maxChunks: 0},
		{name: "Bounded", maxChunks: 256},
	} {
		b.Run(tc.name, func(b *testing.B) {
			// 9x9 = 81 warmed chunks.
			c := newWarmedBenchCache(tc.maxChunks, 4)
			b.ReportAllocs()
			b.ResetTimer()
			var sink uint16
			for i := 0; i < b.N; i++ {
				cx := (i % 9) - 4
				cz := ((i / 9) % 9) - 4
				sink ^= c.GetBlock((cx<<4)|(i&15), FlatSurfaceY, (cz<<4)|((i>>4)&15))
			}
			if sink == 0xFFFF {
				b.Fatal("unreachable")
			}
		})
	}
}

func BenchmarkCacheGetBlockAcrossChunksParallel(b *testing.B) {
	for _, tc := range []struct {
		name      string
		maxChunks int
	}{
		{name: "Unbounded", maxChunks: 0},
		{name: "Bounded", maxChunks: 256},
	} {
		b.Run(tc.name, func(b *testing.B) {
			// 9x9 = 81 warmed chunks.
			c := newWarmedBenchCache(tc.maxChunks, 4)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				var sink uint16
				i := 0
				for pb.Next() {
					cx := (i % 9) - 4
					cz := ((i / 9) % 9) - 4
					sink ^= c.GetBlock((cx<<4)|(i&15), FlatSurfaceY, (cz<<4)|((i>>4)&15))
					i++
				}
				if sink == 0xFFFF {
					b.Fatal("unreachable")
				}
			})
		})
	}
}

func populateBenchEntities(n int, spreadChunks int) (*EntityManager, []int32) {
	em := NewEntityManager()
	ids := make([]int32, n)
	for i := 0; i < n; i++ {
		cx := 0
		cz := 0
		if spreadChunks > 1 {
			cx = (i % spreadChunks) - spreadChunks/2
			cz = ((i / spreadChunks) % spreadChunks) - spreadChunks/2
		}
		ids[i] = em.Add(&Entity{
			TypeID:    1,
			TypeName:  "minecraft:zombie",
			Dimension: DimensionOverworld,
			X:         float64(cx*16) + float64(i%16) + 0.5,
			Y:         64,
			Z:         float64(cz*16) + float64((i/16)%16) + 0.5,
		})
	}
	return em, ids
}

func BenchmarkEntityManagerMoveSameChunk(b *testing.B) {
	for _, n := range []int{100, 500} {
		b.Run(fmt.Sprintf("Entities%d", n), func(b *testing.B) {
			em, ids := populateBenchEntities(n, 8)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				id := ids[i%n]
				em.Update(id, func(e *Entity) {
					baseX := float64(int(e.X)>>4) * 16
					e.X = baseX + float64((i & 15)) + 0.25
				})
			}
		})
	}
}

func BenchmarkEntityManagerMoveCrossChunk(b *testing.B) {
	for _, tc := range []struct {
		name   string
		n      int
		spread int
	}{
		{name: "Entities100_Spread", n: 100, spread: 8},
		{name: "Entities500_Spread", n: 500, spread: 8},
		{name: "Entities500_DenseBucket", n: 500, spread: 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			em, ids := populateBenchEntities(tc.n, tc.spread)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				id := ids[i%tc.n]
				step := float64(((i / tc.n) & 1) * 16)
				em.Update(id, func(e *Entity) {
					if tc.spread == 1 {
						e.X = step + 4.5
					} else {
						e.X += 16.0
						if e.X > 128 {
							e.X -= 256
						}
					}
				})
			}
		})
	}
}

func BenchmarkEntityManagerWithinRadius(b *testing.B) {
	for _, n := range []int{100, 500} {
		for _, radius := range []int32{2, 8} {
			b.Run(fmt.Sprintf("AppendNil/Entities%d_R%d", n, radius), func(b *testing.B) {
				em, _ := populateBenchEntities(n, 8)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					res := em.AppendInChunkRange(nil, 0, 0, radius)
					if len(res) == 0 {
						b.Fatal("expected entities")
					}
				}
			})
			b.Run(fmt.Sprintf("AppendReuse/Entities%d_R%d", n, radius), func(b *testing.B) {
				em, _ := populateBenchEntities(n, 8)
				buf := make([]Entity, 0, n)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					buf = em.AppendInChunkRange(buf[:0], 0, 0, radius)
					if len(buf) == 0 {
						b.Fatal("expected entities")
					}
				}
			})
			b.Run(fmt.Sprintf("ForEach/Entities%d_R%d", n, radius), func(b *testing.B) {
				em, _ := populateBenchEntities(n, 8)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					count := 0
					em.ForEachInChunkRange(0, 0, radius, func(Entity) {
						count++
					})
					if count == 0 {
						b.Fatal("expected entities")
					}
				}
			})
			b.Run(fmt.Sprintf("ParallelAppendReuse/Entities%d_R%d", n, radius), func(b *testing.B) {
				em, _ := populateBenchEntities(n, 8)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					buf := make([]Entity, 0, n)
					for pb.Next() {
						buf = em.AppendInChunkRange(buf[:0], 0, 0, radius)
						if len(buf) == 0 {
							b.Fatal("expected entities")
						}
					}
				})
			})
		}
	}
}

func BenchmarkEntityManagerInChunk(b *testing.B) {
	for _, n := range []int{100, 500} {
		b.Run(fmt.Sprintf("Serial/Entities%d", n), func(b *testing.B) {
			em, _ := populateBenchEntities(n, 4)
			buf := make([]Entity, 0, n)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cx := int32((i % 4) - 2)
				cz := int32(((i / 4) % 4) - 2)
				buf = em.AppendInChunkRange(buf[:0], cx, cz, 0)
				_ = em.ChunkCount(cx, cz)
			}
		})
		b.Run(fmt.Sprintf("Parallel/Entities%d", n), func(b *testing.B) {
			em, _ := populateBenchEntities(n, 4)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				buf := make([]Entity, 0, n)
				i := 0
				for pb.Next() {
					cx := int32((i % 4) - 2)
					cz := int32(((i / 4) % 4) - 2)
					buf = em.AppendInChunkRange(buf[:0], cx, cz, 0)
					_ = em.ChunkCount(cx, cz)
					i++
				}
			})
		})
	}
}

func BenchmarkEntityManagerAppendAll(b *testing.B) {
	for _, n := range []int{100, 500} {
		b.Run(fmt.Sprintf("Nil/Entities%d", n), func(b *testing.B) {
			em, _ := populateBenchEntities(n, 8)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				res := em.AppendAll(nil)
				if len(res) != n {
					b.Fatalf("len = %d, want %d", len(res), n)
				}
			}
		})
	}
}

func TestCacheGetBlockBoundedLRUPreservesAccessed(t *testing.T) {
	c := NewCacheWithLimit(256, flatGen(), nil, 4)
	c.Frame(0, 0) // A
	c.Frame(1, 0) // B
	c.Frame(2, 0) // C
	c.Frame(3, 0) // D

	// Read from A via GetBlock; A should be kept ahead of B.
	if got := c.GetBlock(0, SeaLevel, 0); got != 0 {
		t.Fatalf("GetBlock(0,SeaLevel,0) = %d, want 0", got)
	}
	c.Frame(4, 0) // E -> should evict B, not A

	if !hasChunk(c, 0, 0) {
		t.Fatal("(0,0)/A should survive eviction after GetBlock access")
	}
	if hasChunk(c, 1, 0) {
		t.Fatal("(1,0)/B should have been evicted as LRU")
	}
	if got := cachedCount(c); got > 4 {
		t.Fatalf("cached count = %d, want <= 4", got)
	}

	// Access every resident chunk via GetBlock, then insert another chunk:
	// capacity must still be enforced and the newly inserted chunk must stay.
	for _, cx := range []int32{0, 2, 3, 4} {
		_ = c.GetBlock(int(cx)<<4, SeaLevel, 0)
	}
	c.Frame(5, 0)
	if got := cachedCount(c); got > 4 {
		t.Fatalf("cached count after all-accessed eviction = %d, want <= 4", got)
	}
	if !hasChunk(c, 5, 0) {
		t.Fatal("newly inserted chunk (5,0) should remain cached")
	}
}

func TestCacheConcurrentGetSetEvictRace(t *testing.T) {
	for _, maxChunks := range []int{0, 6} {
		name := fmt.Sprintf("maxChunks=%d", maxChunks)
		t.Run(name, func(t *testing.T) {
			c := NewCacheWithLimit(256, flatGen(), nil, maxChunks)
			var wg sync.WaitGroup
			stop := make(chan struct{})

			// Readers calling GetBlock, IsChunkLoaded, HasFrame, SafeSpawnY, DimensionType.
			for r := 0; r < 6; r++ {
				wg.Add(1)
				go func(seed int64) {
					defer wg.Done()
					rng := rand.New(rand.NewSource(seed))
					for {
						select {
						case <-stop:
							return
						default:
						}
						cx := int32(rng.Intn(12) - 6)
						cz := int32(rng.Intn(4) - 2)
						_ = c.GetBlock(int(cx)<<4+rng.Intn(16), SeaLevel, int(cz)<<4+rng.Intn(16))
						_ = c.IsChunkLoaded(cx, cz)
						_ = c.HasFrame(cx, cz)
						if rng.Intn(16) == 0 {
							_, _ = c.SafeSpawnY(int(cx)<<4, int(cz)<<4)
							_ = c.DimensionType()
						}
					}
				}(int64(r + 1))
			}

			// Writers mutating blocks and triggering Frame loads / LRU evictions.
			for w := 0; w < 3; w++ {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					for i := 0; i < 60; i++ {
						cx := int32((i+id)%12 - 6)
						cz := int32((i/12)%4 - 2)
						state := StateStone
						if i%2 == 0 {
							state = StateBedrock
						}
						c.SetBlock(int(cx)<<4+2, SeaLevel, int(cz)<<4+2, state)
						_ = c.Frame(cx, cz)
					}
				}(w)
			}

			// Run a short burst then stop readers cleanly.
			for i := 0; i < 80; i++ {
				cx := int32(i%12 - 6)
				_ = c.GetBlock(int(cx)<<4, SeaLevel, 0)
			}
			close(stop)
			wg.Wait()

			if maxChunks > 0 {
				if got := cachedCount(c); got > maxChunks {
					t.Fatalf("final cached count = %d, want <= %d", got, maxChunks)
				}
			}
		})
	}
}

func TestEntityManagerSpatialIndexInvariants(t *testing.T) {
	em := NewEntityManager()
	var stepCalls atomic.Int32
	var lastDim string
	var lastX, lastY, lastZ int
	em.SetStepCallback(func(dim string, x, y, z int) {
		stepCalls.Add(1)
		lastDim, lastX, lastY, lastZ = dim, x, y, z
	})

	// Add 60 entities into the same negative chunk (-1, -1).
	ids := make([]int32, 60)
	for i := 0; i < len(ids); i++ {
		ids[i] = em.Add(&Entity{
			TypeID:    1,
			TypeName:  "minecraft:zombie",
			Dimension: DimensionOverworld,
			X:         -4.25,
			Y:         64.9,
			Z:         -12.75,
		})
	}
	if got := em.ChunkCount(-1, -1); got != 60 {
		t.Fatalf("ChunkCount(-1,-1) = %d, want 60", got)
	}
	if got := stepCalls.Load(); got != 60 {
		t.Fatalf("stepCalls after 60 adds = %d, want 60", got)
	}
	if lastDim != DimensionOverworld || lastX != -5 || lastY != 64 || lastZ != -13 {
		t.Fatalf("last step = (%q, %d, %d, %d), want (%q, -5, 64, -13)", lastDim, lastX, lastY, lastZ, DimensionOverworld)
	}

	// Remove from beginning, middle, and end to stress O(1) swap-remove index tracking.
	for _, idx := range []int{0, 29, 59, 1, 28, 58, 15} {
		em.Remove(ids[idx])
		ids[idx] = 0
	}
	if got := em.Count(); got != 53 {
		t.Fatalf("Count after removals = %d, want 53", got)
	}
	if got := em.ChunkCount(-1, -1); got != 53 {
		t.Fatalf("ChunkCount(-1,-1) after removals = %d, want 53", got)
	}

	// Move half the surviving entities to chunk (3, -2), keep half in (-1, -1).
	moved := 0
	for i, id := range ids {
		if id == 0 {
			continue
		}
		if i%2 == 0 {
			em.Update(id, func(e *Entity) {
				e.X = 50.5  // chunk 3
				e.Z = -20.5 // chunk -2
			})
			moved++
		} else {
			em.Update(id, func(e *Entity) {
				e.X = -8.5 // still chunk -1
				e.Z = -2.5 // still chunk -1
			})
		}
	}
	stay := 53 - moved
	if got := em.ChunkCount(-1, -1); got != stay {
		t.Fatalf("ChunkCount(-1,-1) = %d, want %d", got, stay)
	}
	if got := em.ChunkCount(3, -2); got != moved {
		t.Fatalf("ChunkCount(3,-2) = %d, want %d", got, moved)
	}

	// Negative radius returns empty.
	if got := em.AppendInChunkRange(nil, 0, 0, -1); len(got) != 0 {
		t.Fatalf("negative radius returned %d entities, want 0", len(got))
	}

	// Large radius (sparse world > grid) must find all 53 entities.
	allLarge := em.AppendInChunkRange(nil, 0, 0, 10)
	if len(allLarge) != 53 {
		t.Fatalf("AppendInChunkRange(r=10) = %d, want 53", len(allLarge))
	}
	forEachCount := 0
	em.ForEachInChunkRange(0, 0, 10, func(Entity) { forEachCount++ })
	if forEachCount != 53 {
		t.Fatalf("ForEachInChunkRange(r=10) = %d, want 53", forEachCount)
	}

	// Reused slice buffer preserves existing prefix.
	prefix := []Entity{{ID: -99}}
	combined := em.AppendInChunkRange(prefix, 3, -2, 0)
	if len(combined) != 1+moved || combined[0].ID != -99 {
		t.Fatalf("AppendInChunkRange with prefix: len=%d firstID=%d, want len=%d firstID=-99", len(combined), combined[0].ID, 1+moved)
	}

	// Remove all remaining entities and verify clean empty buckets.
	for _, id := range ids {
		if id != 0 {
			em.Remove(id)
		}
	}
	if em.Count() != 0 || em.ChunkCount(-1, -1) != 0 || em.ChunkCount(3, -2) != 0 {
		t.Fatalf("manager not empty after removing all: count=%d c1=%d c2=%d",
			em.Count(), em.ChunkCount(-1, -1), em.ChunkCount(3, -2))
	}
}

func TestEntityManagerConcurrentStressRace(t *testing.T) {
	em := NewEntityManager()
	var steps atomic.Int64
	em.SetStepCallback(func(string, int, int, int) {
		steps.Add(1)
	})

	// Seed a baseline pool of entities.
	var idsMu sync.Mutex
	ids := make([]int32, 0, 200)
	for i := 0; i < 100; i++ {
		id := em.Add(&Entity{
			TypeID:    1,
			TypeName:  "minecraft:cow",
			Dimension: DimensionOverworld,
			X:         float64((i%8)-4)*16 + 4,
			Y:         64,
			Z:         float64(((i/8)%8)-4)*16 + 4,
		})
		ids = append(ids, id)
	}

	var wg sync.WaitGroup

	// Concurrent movers (same-chunk + cross-chunk).
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < 400; i++ {
				idsMu.Lock()
				if len(ids) == 0 {
					idsMu.Unlock()
					continue
				}
				id := ids[rng.Intn(len(ids))]
				idsMu.Unlock()
				em.Update(id, func(e *Entity) {
					if rng.Intn(3) == 0 {
						e.X = float64(rng.Intn(160)-80) + 0.5
						e.Z = float64(rng.Intn(160)-80) + 0.5
					} else {
						e.X += 0.1
					}
				})
			}
		}(int64(w + 10))
	}

	// Concurrent adders + removers.
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < 200; i++ {
				id := em.Add(&Entity{
					TypeID:    2,
					TypeName:  "minecraft:sheep",
					Dimension: DimensionOverworld,
					X:         float64(rng.Intn(128)-64) + 0.5,
					Y:         64,
					Z:         float64(rng.Intn(128)-64) + 0.5,
				})
				idsMu.Lock()
				ids = append(ids, id)
				var removeID int32
				if len(ids) > 120 {
					idx := rng.Intn(len(ids))
					removeID = ids[idx]
					ids[idx] = ids[len(ids)-1]
					ids = ids[:len(ids)-1]
				}
				idsMu.Unlock()
				if removeID != 0 {
					em.Remove(removeID)
				}
			}
		}(int64(w + 100))
	}

	// Concurrent spatial queries.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			buf := make([]Entity, 0, 128)
			for i := 0; i < 300; i++ {
				cx := int32(rng.Intn(10) - 5)
				cz := int32(rng.Intn(10) - 5)
				radius := int32(rng.Intn(6))
				buf = em.AppendInChunkRange(buf[:0], cx, cz, radius)
				em.ForEachInChunkRange(cx, cz, radius, func(Entity) {})
				_ = em.ChunkCount(cx, cz)
				_ = em.Count()
				if i%10 == 0 {
					_ = em.All()
					buf = em.AppendAll(buf[:0])
				}
			}
		}(int64(r + 200))
	}

	wg.Wait()

	// Verify spatial index consistency after all concurrent operations settle.
	all := em.All()
	if got := em.Count(); got != len(all) {
		t.Fatalf("Count() = %d, len(All()) = %d", got, len(all))
	}
	byChunk := make(map[ChunkPos]int)
	for _, e := range all {
		cp := e.ChunkPos()
		byChunk[cp]++
		if got := em.Get(e.ID); got == nil || got.ID != e.ID {
			t.Fatalf("Get(%d) = %+v, want matching entity", e.ID, got)
		}
	}
	for cp, want := range byChunk {
		if got := em.ChunkCount(cp.X, cp.Z); got != want {
			t.Fatalf("ChunkCount(%v) = %d, want %d", cp, got, want)
		}
	}
	if steps.Load() == 0 {
		t.Fatal("expected step callbacks to run")
	}
}
