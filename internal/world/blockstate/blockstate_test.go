package blockstate

import (
	"math/rand"
	"sync"
	"testing"
)

func TestBlockStateRegistryCompletenessAndProperties(t *testing.T) {
	if err := AuditBlockRegistryAgainstVanillaReport(); err != nil {
		t.Fatalf("AuditBlockRegistryAgainstVanillaReport: %v", err)
	}
	if got := TotalBlockCount(); got != VanillaTotalBlockCount {
		t.Fatalf("TotalBlockCount = %d, want %d", got, VanillaTotalBlockCount)
	}
	if LightOpacity(StateAir) != 0 || LightOpacity(StateStone) != 15 {
		t.Fatalf("unexpected opacities: air=%d stone=%d", LightOpacity(StateAir), LightOpacity(StateStone))
	}
	if !IsSolidState(StateStone) || IsSolidState(StateAir) {
		t.Fatalf("IsSolidState mismatch")
	}
	if !BlocksMotionOrFluid(StateWater) || BlocksMotionOrFluid(StateAir) {
		t.Fatalf("BlocksMotionOrFluid mismatch")
	}
	if BlocksMotionNoLeaves(StateOakLeaf) {
		t.Fatalf("StateOakLeaf should not block MOTION_BLOCKING_NO_LEAVES")
	}
}

func TestBlockStateTagsShapesSoundsHardnessConcurrent(t *testing.T) {
	// Verify tags, collision boxes, sound groups, hardness, items, and AABB under -race.
	if len(AllBlockTagNames()) == 0 {
		t.Fatalf("expected non-zero vanilla block tag count")
	}
	if !HasBlockTag(StateOakLog, "minecraft:logs") {
		t.Fatalf("StateOakLog missing #minecraft:logs tag")
	}
	if !HasBlockNameTag("minecraft:stone", "minecraft:mineable/pickaxe") {
		t.Fatalf("minecraft:stone missing #minecraft:mineable/pickaxe")
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(id + 1)))
			for i := 0; i < 50; i++ {
				if got := BlockName(StateStone); got != "minecraft:stone" {
					t.Errorf("BlockName(StateStone) = %q", got)
				}
				if boxes := BlockCollisionBoxes(StateStone); len(boxes) != 1 {
					t.Errorf("BlockCollisionBoxes(StateStone) len = %d", len(boxes))
				}
				if boxes := BlockCollisionBoxes(StateAir); len(boxes) != 0 {
					t.Errorf("BlockCollisionBoxes(StateAir) len = %d", len(boxes))
				}
				sg := BlockSoundGroupForState(StateStone)
				if sg.BreakSound == "" {
					t.Errorf("empty break sound for stone")
				}
				if h := BlockHardness(StateStone); h != 1.5 {
					t.Errorf("BlockHardness(StateStone) = %v, want 1.5", h)
				}
				if !CanHarvestBlockWithTool(StateStone, "minecraft:wooden_pickaxe") {
					t.Errorf("wooden_pickaxe should harvest stone")
				}
				if CanHarvestBlockWithTool(StateStone, "") {
					t.Errorf("empty hand should not harvest stone")
				}
				_ = OreDropsMultiplier(3, rng)
				st := TurtleEggState(3, 1)
				eggs, hatch, ok := TurtleEggCountAndHatch(st)
				if !ok || eggs != 3 || hatch != 1 {
					t.Errorf("TurtleEggState round-trip = (%d,%d,%v)", eggs, hatch, ok)
				}
				stack := NewNamedItemStack("minecraft:stone", 16)
				if stack.IsEmpty() || stack.ResolvedID() != "minecraft:stone" {
					t.Errorf("NewNamedItemStack mismatch: %+v", stack)
				}
				box := PlayerAABB(1.0, 64.0, 2.0)
				if box.HeightY() < 1.79 || box.HeightY() > 1.81 {
					t.Errorf("PlayerAABB height = %v", box.HeightY())
				}
			}
		}(g)
	}
	wg.Wait()
}
