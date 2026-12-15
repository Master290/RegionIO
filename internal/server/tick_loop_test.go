package server

import (
	"context"
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"

	"regionio/internal/world"
)

func newTickLoopTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(srv.Close)
	// Ensure at least one chunk is loaded so block updates and random ticks do real work.
	_ = srv.Chunks().GetBlock(0, world.FlatSurfaceY, 0)
	return srv
}

func TestTickOncePhasesAndUnifiedMSPTSubsystems(t *testing.T) {
	srv := newTickLoopTestServer(t)
	rng := rand.New(rand.NewSource(42))

	if !srv.StartDebugProfiler() {
		t.Fatal("StartDebugProfiler returned false")
	}

	const ticks = 5
	for i := 0; i < ticks; i++ {
		phases := srv.tickOnce(rng)
		if phases.Total <= 0 {
			t.Fatalf("tick %d: phases.Total = %v, want > 0", i, phases.Total)
		}
	}

	report, ok := srv.StopDebugProfiler()
	if !ok {
		t.Fatal("StopDebugProfiler returned false")
	}
	if report.Ticks != ticks {
		t.Fatalf("debug report ticks = %d, want %d", report.Ticks, ticks)
	}

	for _, name := range []string{"block_updates", "random_ticks"} {
		sub, found := report.ByName[name]
		if !found {
			t.Fatalf("debug report missing subsystem %q", name)
		}
		if sub.Calls < ticks {
			t.Fatalf("subsystem %q Calls = %d, want >= %d", name, sub.Calls, ticks)
		}
		if sub.TotalTime <= 0 {
			t.Fatalf("subsystem %q TotalTime = %v, want > 0", name, sub.TotalTime)
		}
	}

	// Unified profiler: both MSPTStats (/mspt) and TickMetrics reflect the same ticks.
	mspt := srv.MSPTStats()
	if mspt.Samples != ticks {
		t.Fatalf("MSPTStats.Samples = %d, want %d", mspt.Samples, ticks)
	}
	if mspt.MeanMSPT <= 0 {
		t.Fatalf("MSPTStats.MeanMSPT = %v, want > 0", mspt.MeanMSPT)
	}

	metrics := srv.TickMetrics()
	if metrics.TotalTicks != ticks {
		t.Fatalf("TickMetrics.TotalTicks = %d, want %d", metrics.TotalTicks, ticks)
	}
	if !reflect.DeepEqual(metrics.LastPhaseOrder, TickPhaseOrder) {
		t.Fatalf("TickMetrics.LastPhaseOrder = %v, want %v", metrics.LastPhaseOrder, TickPhaseOrder)
	}
	if metrics.AverageMSPT <= 0 {
		t.Fatalf("TickMetrics.AverageMSPT = %v, want > 0", metrics.AverageMSPT)
	}
}

func TestTickLoopEntityLoopRecordsRandomTicksAndBlockUpdates(t *testing.T) {
	srv := newTickLoopTestServer(t)

	if !srv.StartDebugProfiler() {
		t.Fatal("StartDebugProfiler returned false")
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv.StartSpawning(ctx, nil)
	time.Sleep(160 * time.Millisecond)
	cancel()
	srv.StopSpawning()

	report, ok := srv.StopDebugProfiler()
	if !ok {
		t.Fatal("StopDebugProfiler returned false")
	}
	if report.Ticks < 1 {
		t.Fatalf("expected live entityTickLoop to record >= 1 tick, got %d", report.Ticks)
	}
	for _, name := range []string{"block_updates", "random_ticks"} {
		sub := report.ByName[name]
		if sub.Calls < 1 || sub.TotalTime <= 0 {
			t.Fatalf("live entityTickLoop subsystem %q = %+v, want Calls>=1 and TotalTime>0", name, sub)
		}
	}

	mspt := srv.MSPTStats()
	metrics := srv.TickMetrics()
	if mspt.Samples == 0 || metrics.TotalTicks == 0 {
		t.Fatalf("expected unified profiler samples > 0, got mspt=%+v metrics=%+v", mspt, metrics)
	}
}

func TestTickOnceConcurrentMetricsRace(t *testing.T) {
	srv := newTickLoopTestServer(t)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = srv.MSPTStats()
				_ = srv.TickMetrics()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = srv.RecordTickOverload(2500 * time.Millisecond)
				if srv.StartDebugProfiler() {
					_, _ = srv.StopDebugProfiler()
				}
			}
		}
	}()

	rng := rand.New(rand.NewSource(99))
	for i := 0; i < 10; i++ {
		snap := srv.StepServerTick(rng)
		if !reflect.DeepEqual(snap.LastPhaseOrder, TickPhaseOrder) {
			close(stop)
			wg.Wait()
			t.Fatalf("LastPhaseOrder = %v, want %v", snap.LastPhaseOrder, TickPhaseOrder)
		}
	}

	close(stop)
	wg.Wait()

	if got := srv.TickMetrics().TotalTicks; got < 10 {
		t.Fatalf("TotalTicks = %d, want >= 10", got)
	}
}

func TestDroppedBookEntityMetaIsolationAndCleanup(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1

	srv1, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(srv1): %v", err)
	}
	srv2, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		srv1.Close()
		t.Fatalf("NewWithCache(srv2): %v", err)
	}
	defer srv2.Close()

	// Both servers store dropped book metadata for the exact same entity ID.
	const sharedEntityID int32 = 777123
	srv1.SetDroppedBookEntityMeta(sharedEntityID, &WritableBookContent{
		Pages: []FilterableString{{Raw: "server-1-page"}},
	}, nil)
	srv2.SetDroppedBookEntityMeta(sharedEntityID, nil, &WrittenBookContent{
		Title:  FilterableString{Raw: "Server 2 Chronicle"},
		Author: "CoreArch",
		Pages:  []FilterableComponent{{Raw: ChatComponent{Text: "server-2-page"}}},
	})

	// SpawnBookItemEntityInDimension must also scope metadata to its owning server.
	spawnedID, _ := srv1.SpawnBookItemEntityInDimension(
		world.DimensionOverworld, 10.5, float64(world.FlatSurfaceY+1), 10.5,
		world.NewNamedItemStack(WritableBookItemID, 1),
		&WritableBookContent{Pages: []FilterableString{{Raw: "spawned-on-srv1"}}},
		nil,
	)
	if spawnedID <= 0 {
		t.Fatalf("SpawnBookItemEntityInDimension returned id=%d, want > 0", spawnedID)
	}

	// Verify strict per-server isolation for sharedEntityID.
	wrt1, sgn1, ok1 := srv1.GetDroppedBookEntityMeta(sharedEntityID)
	if !ok1 || wrt1 == nil || sgn1 != nil || len(wrt1.Pages) != 1 || wrt1.Pages[0].Raw != "server-1-page" {
		t.Fatalf("srv1 meta mismatch: ok=%v wrt=%+v sgn=%+v", ok1, wrt1, sgn1)
	}
	wrt2, sgn2, ok2 := srv2.GetDroppedBookEntityMeta(sharedEntityID)
	if !ok2 || wrt2 != nil || sgn2 == nil || sgn2.Title.Raw != "Server 2 Chronicle" {
		t.Fatalf("srv2 meta mismatch: ok=%v wrt=%+v sgn=%+v", ok2, wrt2, sgn2)
	}

	// Closing srv1 must purge ALL droppedBookEntityMetas entries owned by srv1,
	// while leaving srv2's entries completely intact.
	srv1.Close()

	if _, _, stillPresent := srv1.GetDroppedBookEntityMeta(sharedEntityID); stillPresent {
		t.Fatal("expected srv1.Close() to purge sharedEntityID from droppedBookEntityMetas")
	}
	if _, _, stillPresent := srv1.GetDroppedBookEntityMeta(spawnedID); stillPresent {
		t.Fatal("expected srv1.Close() to purge spawnedID from droppedBookEntityMetas")
	}
	droppedBookEntityMetas.Range(func(k, _ any) bool {
		if key, ok := k.(serverEntityKey); ok && key.srv == srv1 {
			t.Fatalf("leaked droppedBookEntityMetas entry for closed srv1: %+v", key)
		}
		return true
	})

	// srv2's entry must still be intact.
	if _, sgn2After, ok2After := srv2.GetDroppedBookEntityMeta(sharedEntityID); !ok2After || sgn2After == nil || sgn2After.Title.Raw != "Server 2 Chronicle" {
		t.Fatalf("srv2 meta corrupted after srv1.Close(): ok=%v sgn=%+v", ok2After, sgn2After)
	}

	// Closing srv2 purges srv2's entries too.
	srv2.Close()
	droppedBookEntityMetas.Range(func(k, _ any) bool {
		if key, ok := k.(serverEntityKey); ok && key.srv == srv2 {
			t.Fatalf("leaked droppedBookEntityMetas entry for closed srv2: %+v", key)
		}
		return true
	})
}
