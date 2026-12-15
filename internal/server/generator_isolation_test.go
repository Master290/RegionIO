package server

import (
	"context"
	"sync"
	"testing"

	"regionio/internal/world"
)

// TestServerMultiInstanceGeneratorIsolation verifies that two concurrent Server
// instances with different seeds and GenWorkers remain fully isolated: neither
// overwrites the other's filtered batch generator nor mutates global
// world.GeneratorWorkers().
func TestServerMultiInstanceGeneratorIsolation(t *testing.T) {
	globalBefore := world.GeneratorWorkers()

	cfgA := DefaultConfig()
	cfgA.WorldDir = ""
	cfgA.WorldSeed = 12345
	cfgA.GenWorkers = 1
	cfgA.MaxCachedChunks = 64

	cfgB := DefaultConfig()
	cfgB.WorldDir = ""
	cfgB.WorldSeed = 98765
	cfgB.GenWorkers = 3
	cfgB.MaxCachedChunks = 64

	srvA, err := New(cfgA)
	if err != nil {
		t.Fatalf("New(cfgA): %v", err)
	}
	defer srvA.Close()

	srvB, err := New(cfgB)
	if err != nil {
		t.Fatalf("New(cfgB): %v", err)
	}
	defer srvB.Close()

	if got := world.GeneratorWorkers(); got != globalBefore {
		t.Fatalf("server.New mutated global world.GeneratorWorkers(): got %d, want %d", got, globalBefore)
	}
	if got := srvA.Chunks().FrameWorkers(); got != 2 {
		t.Fatalf("srvA FrameWorkers = %d, want 2", got)
	}
	if got := srvB.Chunks().FrameWorkers(); got != 3 {
		t.Fatalf("srvB FrameWorkers = %d, want 3", got)
	}

	ctx := context.Background()
	var (
		wg         sync.WaitGroup
		errA, errB error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errA = srvA.Chunks().PreloadErrContext(ctx, 0, 0)
	}()
	go func() {
		defer wg.Done()
		errB = srvB.Chunks().PreloadErrContext(ctx, 0, 0)
	}()
	wg.Wait()

	if errA != nil {
		t.Fatalf("srvA PreloadErrContext(0,0): %v", errA)
	}
	if errB != nil {
		t.Fatalf("srvB PreloadErrContext(0,0): %v", errB)
	}

	// Compare against standalone reference batch generators for each seed.
	_, refBatchGenA := world.NewVanillaLiveGenerators(cfgA.WorldSeed)
	_, refBatchGenB := world.NewVanillaLiveGenerators(cfgB.WorldSeed)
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

	diffAB := false
	for y := world.MinY; y < world.MinY+world.WorldHeight; y += 4 {
		for z := 0; z < 16; z += 4 {
			for x := 0; x < 16; x += 4 {
				gotA := srvA.Chunks().GetBlock(x, y, z)
				gotB := srvB.Chunks().GetBlock(x, y, z)
				wantA := refA.GetBlock(x, y, z)
				wantB := refB.GetBlock(x, y, z)
				if gotA != wantA {
					t.Fatalf("srvA block(%d,%d,%d) = %d, want %d (seed %d)", x, y, z, gotA, wantA, cfgA.WorldSeed)
				}
				if gotB != wantB {
					t.Fatalf("srvB block(%d,%d,%d) = %d, want %d (seed %d)", x, y, z, gotB, wantB, cfgB.WorldSeed)
				}
				if gotA != gotB {
					diffAB = true
				}
			}
		}
	}
	if !diffAB {
		t.Fatalf("srvA and srvB produced identical terrain for distinct seeds %d and %d", cfgA.WorldSeed, cfgB.WorldSeed)
	}
}
