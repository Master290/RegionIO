package world

import (
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

// TestLazyInitConcurrentRaceFree exercises package-level lazy initializers
// concurrently from many goroutines under -race to ensure none rely on
// unsynchronized booleans or unguarded globals.
func TestLazyInitConcurrentRaceFree(t *testing.T) {
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)

	results := make([]uint16, workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			<-start

			initVegetationWater()
			results[i] = vegetationWaterID

			initMonsterRoomTables()
			initWorldSculkStates()
			initTrialVaultStates()
			initRuinPieceStates()
			initMineshaftStates()
			initStrongholdStates()
			initBuriedTreasureStates()
			initRuinedPieceStates()
			initSpringFluidTables()
			initShowcaseStateTable()
			ensureBlockTagsLoaded()

			_ = loadBiomeTable()
			_ = loadNetherBlocks()
			_ = loadEndBlocks()
			_ = loadFarmingFeatureSet()
			_ = getNFBlocks()
			_ = isSculkCollisionFullBlock(StateStone)
			_, _, _, _ = ClassifyCopperBlockName("minecraft:copper_block")
			_, _ = BlockRegistryID("minecraft:stone")
			_ = ItemIDToName(1)

			if _, err := worldgen.LoadFeatureSet(); err != nil {
				t.Errorf("LoadFeatureSet: %v", err)
			}
			if _, err := worldgen.LoadStructureSets(); err != nil {
				t.Errorf("LoadStructureSets: %v", err)
			}
			if _, err := worldgen.LoadJigsawDataRegistry(); err != nil {
				t.Errorf("LoadJigsawDataRegistry: %v", err)
			}
			if _, err := worldgen.LoadLootAndSpawnerRegistry(); err != nil {
				t.Errorf("LoadLootAndSpawnerRegistry: %v", err)
			}
			_ = worldgen.StructureIndexInStep("mineshaft")
			_, _ = worldgen.StructureStepOverride("mineshaft")
		}()
	}

	close(start)
	wg.Wait()

	if vegetationWaterID == 0 {
		t.Fatal("initVegetationWater left vegetationWaterID == 0")
	}
	for i, got := range results {
		if got != vegetationWaterID {
			t.Fatalf("worker %d observed vegetationWaterID = %d, want %d", i, got, vegetationWaterID)
		}
	}
}

// TestStructureOverrideConcurrentRaceFree verifies that concurrent reads and
// writes of worldgen structure overrides do not race.
func TestStructureOverrideConcurrentRaceFree(t *testing.T) {
	defer func() {
		worldgen.SetStructureIndexOverride("lazy_init_race_probe", -1)
		worldgen.SetStructureStepOverride("lazy_init_race_probe", -1)
	}()

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 64; j++ {
				if i%2 == 0 {
					worldgen.SetStructureIndexOverride("lazy_init_race_probe", j)
					worldgen.SetStructureStepOverride("lazy_init_race_probe", j)
				} else {
					_ = worldgen.StructureIndexInStep("lazy_init_race_probe")
					_, _ = worldgen.StructureStepOverride("lazy_init_race_probe")
				}
			}
		}()
	}
	close(start)
	wg.Wait()
}
