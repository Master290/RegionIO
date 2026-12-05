package server

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"regionio/internal/world"
)

func newHopperPerfServer(tb testing.TB) (*Server, *world.Cache) {
	tb.Helper()
	_ = DefaultRecipeBook()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	return srv, srv.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
}

func BenchmarkTickHoppersIdle(b *testing.B) {
	for _, count := range []int{100} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			st := HopperBlockState("down", true)
			for i := 0; i < count; i++ {
				x := 10 + (i%10)*2
				z := 10 + (i/10)*2
				cache.SetBlock(x, 65, z, st)
				srv.GetOrCreateHopper(dim, x, 65, z)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersCooldown(b *testing.B) {
	for _, count := range []int{100} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			st := HopperBlockState("down", true)
			for i := 0; i < count; i++ {
				x := 10 + (i%10)*2
				z := 10 + (i/10)*2
				cache.SetBlock(x, 65, z, st)
				srv.GetOrCreateHopper(dim, x, 65, z)
			}
			hs := srv.hopperState()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Keep all hoppers on cooldown > 1 so every tick decrements cooldown and skips transfers.
				hs.mu.Lock()
				for _, be := range hs.hoppers {
					be.TransferCooldown = HopperTransferCooldownTicks
				}
				hs.mu.Unlock()
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersLocked(b *testing.B) {
	for _, count := range []int{100} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			st := HopperBlockState("down", false)
			rsBlock, _ := world.BlockStateIDByProperties("minecraft:redstone_block", nil)
			for i := 0; i < count; i++ {
				x := 10 + (i%10)*3
				z := 10 + (i/10)*3
				cache.SetBlock(x, 65, z, st)
				cache.SetBlock(x+1, 65, z, rsBlock)
				srv.GetOrCreateHopper(dim, x, 65, z)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersChainTransfer(b *testing.B) {
	for _, length := range []int{64} {
		b.Run(fmt.Sprintf("%d", length), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			chestSt, _ := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
				"facing": "north", "type": "single", "waterlogged": "false",
			})
			eastHopper := HopperBlockState("east", true)
			downHopper := HopperBlockState("down", true)
			for i := 0; i < length; i++ {
				x := 10 + i
				if i == length-1 {
					cache.SetBlock(x, 65, 10, downHopper)
					cache.SetBlock(x, 64, 10, chestSt)
				} else {
					cache.SetBlock(x, 65, 10, eastHopper)
				}
				if i%4 == 0 {
					srv.SetHopperSlotInDimension(dim, x, 65, 10, 0, world.NewNamedItemStack("minecraft:cobblestone", 64))
				} else {
					srv.GetOrCreateHopper(dim, x, 65, 10)
				}
			}
			cobble := world.NewNamedItemStack("minecraft:cobblestone", 64)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%32 == 0 {
					srv.SetHopperSlotInDimension(dim, 10, 65, 10, 0, cobble)
					srv.SetChestSlotInDim(dim, 10+length-1, 64, 10, 0, world.ItemStack{})
				}
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersSuckItems(b *testing.B) {
	for _, count := range []int{50} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			st := HopperBlockState("down", true)
			for i := 0; i < count; i++ {
				x := 10 + (i%10)*2
				z := 10 + (i/10)*2
				cache.SetBlock(x, 65, z, st)
				srv.GetOrCreateHopper(dim, x, 65, z)
			}
			for i := 0; i < 50; i++ {
				srv.Entities().Add(&world.Entity{
					Dimension: dim,
					TypeName:  "minecraft:pig",
					X:         float64(10+(i%10)*2) + 0.5,
					Y:         68.0,
					Z:         float64(10+(i/10)*2) + 0.5,
				})
			}
			emerald := world.NewNamedItemStack("minecraft:emerald", 1)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				base := (i * 5) % count
				for k := 0; k < 5; k++ {
					idx := (base + k) % count
					x := 10 + (idx%10)*2
					z := 10 + (idx/10)*2
					srv.SpawnItemEntityInDimension(dim, float64(x)+0.5, 66.2, float64(z)+0.5, emerald)
				}
				if i%16 == 0 {
					hs := srv.hopperState()
					hs.mu.Lock()
					for _, be := range hs.hoppers {
						be.Slots = [HopperBlockSlotCount]world.ItemStack{}
						be.TransferCooldown = 0
					}
					hs.mu.Unlock()
				}
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersChestTransfer(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			chestSt, _ := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
				"facing": "north", "type": "single", "waterlogged": "false",
			})
			barrelSt, _ := world.BlockStateIDByProperties("minecraft:barrel", map[string]string{
				"facing": "up", "open": "false",
			})
			downHopper := HopperBlockState("down", true)
			iron := world.NewNamedItemStack("minecraft:iron_ingot", 64)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*3
				z := 10 + (i/8)*3
				if i%2 == 0 {
					cache.SetBlock(x, 66, z, chestSt)
					cache.SetBlock(x, 64, z, chestSt)
				} else {
					cache.SetBlock(x, 66, z, barrelSt)
					cache.SetBlock(x, 64, z, barrelSt)
				}
				cache.SetBlock(x, 65, z, downHopper)
				srv.GetOrCreateHopper(dim, x, 65, z)
				srv.SetChestSlotInDim(dim, x, 66, z, 0, iron)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%32 == 0 {
					for j := 0; j < count; j++ {
						x := 10 + (j%8)*3
						z := 10 + (j/8)*3
						srv.SetChestSlotInDim(dim, x, 66, z, 0, iron)
						srv.SetChestSlotInDim(dim, x, 64, z, 0, world.ItemStack{})
					}
				}
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHoppersFurnaceTransfer(b *testing.B) {
	for _, count := range []int{32} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			furnaceSt, _ := world.BlockStateIDByProperties("minecraft:furnace", map[string]string{
				"facing": "north", "lit": "false",
			})
			downHopper := HopperBlockState("down", true)
			eastHopper := HopperBlockState("east", true)
			rawIron := world.NewNamedItemStack("minecraft:raw_iron", 64)
			coal := world.NewNamedItemStack("minecraft:coal", 64)
			ironIngot := world.NewNamedItemStack("minecraft:iron_ingot", 64)
			for i := 0; i < count; i++ {
				x := 10 + (i%8)*4
				z := 10 + (i/8)*4
				cache.SetBlock(x, 65, z, furnaceSt)
				cache.SetBlock(x, 66, z, downHopper)   // top -> input
				cache.SetBlock(x-1, 65, z, eastHopper) // side -> fuel
				cache.SetBlock(x, 64, z, downHopper)   // bottom -> output
				srv.SetHopperSlotInDimension(dim, x, 66, z, 0, rawIron)
				srv.SetHopperSlotInDimension(dim, x-1, 65, z, 0, coal)
				srv.GetOrCreateHopper(dim, x, 64, z)
				srv.SetFurnaceSlot(x, 65, z, world.FurnaceSlotOutput, ironIngot)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%32 == 0 {
					for j := 0; j < count; j++ {
						x := 10 + (j%8)*4
						z := 10 + (j/8)*4
						srv.SetHopperSlotInDimension(dim, x, 66, z, 0, rawIron)
						srv.SetHopperSlotInDimension(dim, x-1, 65, z, 0, coal)
						srv.SetHopperSlotInDimension(dim, x, 64, z, 0, world.ItemStack{})
						srv.SetFurnaceSlot(x, 65, z, world.FurnaceSlotInput, world.ItemStack{})
						srv.SetFurnaceSlot(x, 65, z, world.FurnaceSlotFuel, world.ItemStack{})
						srv.SetFurnaceSlot(x, 65, z, world.FurnaceSlotOutput, ironIngot)
					}
				}
				srv.TickHoppers()
			}
		})
	}
}

func BenchmarkTickHopperMinecart(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newHopperPerfServer(b)
			dim := world.DimensionOverworld
			chestSt, _ := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
				"facing": "north", "type": "single", "waterlogged": "false",
			})
			downHopper := HopperBlockState("down", true)
			gold := world.NewNamedItemStack("minecraft:gold_ingot", 64)

			type cartEntry struct {
				id int32
				x  float64
				y  float64
				z  float64
			}
			carts := make([]cartEntry, count)
			for i := 0; i < count; i++ {
				bx := 10 + (i%4)*4
				bz := 10 + (i/4)*4
				cache.SetBlock(bx, 66, bz, chestSt)
				cache.SetBlock(bx, 64, bz, downHopper)
				srv.SetChestSlotInDim(dim, bx, 66, bz, 0, gold)
				srv.GetOrCreateHopper(dim, bx, 64, bz)
				eid := srv.Entities().Add(&world.Entity{
					Dimension: dim,
					TypeName:  EntityTypeHopperMinecart,
					X:         float64(bx) + 0.5,
					Y:         65.0,
					Z:         float64(bz) + 0.5,
				})
				srv.ensureVehicleState(eid)
				carts[i] = cartEntry{id: eid, x: float64(bx) + 0.5, y: 65.0, z: float64(bz) + 0.5}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%16 == 0 {
					for j, c := range carts {
						bx := 10 + (j%4)*4
						bz := 10 + (j/4)*4
						srv.SetChestSlotInDim(dim, bx, 66, bz, 0, gold)
						srv.SetHopperSlotInDimension(dim, bx, 64, bz, 0, world.ItemStack{})
						srv.SetHopperTransferCooldown(dim, bx, 64, bz, 0)
						for sIdx := 0; sIdx < HopperBlockSlotCount; sIdx++ {
							srv.SetVehicleContainerSlot(c.id, sIdx, world.ItemStack{})
						}
					}
				}
				for _, c := range carts {
					srv.TickHopperMinecartTransfer(c.id, dim, c.x, c.y, c.z)
				}
			}
		})
	}
}

func TestHopperLookupTableParity(t *testing.T) {
	initHopperLookupTables()

	for id := 0; id < 65536; id++ {
		st := uint16(id)
		name := world.BlockName(st)
		wantHopper := name == "minecraft:hopper"
		if got := IsHopperBlock(st); got != wantHopper {
			t.Fatalf("state %d (%s): IsHopperBlock = %v, want %v", id, name, got, wantHopper)
		}
		if wantHopper {
			props := world.BlockProperties(st)
			wantFacing := strings.ToLower(props["facing"])
			switch wantFacing {
			case "north", "south", "west", "east":
			default:
				wantFacing = "down"
			}
			if got := HopperFacing(st); got != wantFacing {
				t.Fatalf("hopper state %d: HopperFacing = %q, want %q", id, got, wantFacing)
			}
			wantEnabled := props["enabled"] != "false"
			if got := HopperEnabled(st); got != wantEnabled {
				t.Fatalf("hopper state %d: HopperEnabled = %v, want %v", id, got, wantEnabled)
			}
			if roundTrip := HopperBlockState(wantFacing, wantEnabled); roundTrip != st {
				t.Fatalf("HopperBlockState(%q, %v) = %d, want %d", wantFacing, wantEnabled, roundTrip, st)
			}
		}

		wantContainer := false
		if st != world.StateAir {
			if world.IsCopperChestBlock(st) {
				wantContainer = true
			} else {
				switch name {
				case "minecraft:hopper",
					"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
					"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
					"minecraft:brewing_stand",
					"minecraft:dispenser", "minecraft:dropper",
					"minecraft:jukebox",
					"minecraft:composter",
					"minecraft:chiseled_bookshelf",
					"minecraft:crafter",
					"minecraft:decorated_pot":
					wantContainer = true
				default:
					wantContainer = IsShulkerBoxItemOrBlock(name)
				}
			}
		}
		if got := IsHopperContainerBlock(st); got != wantContainer {
			t.Fatalf("state %d (%s): IsHopperContainerBlock = %v, want %v", id, name, got, wantContainer)
		}

		if name == "minecraft:composter" {
			props := world.BlockProperties(st)
			lvl, _ := strconv.Atoi(props["level"])
			if int(hopperBlockMetaTable[st]) != lvl {
				t.Fatalf("composter state %d: table level = %d, want %d", id, hopperBlockMetaTable[st], lvl)
			}
			if composterStateByLevel[lvl] != st {
				t.Fatalf("composterStateByLevel[%d] = %d, want %d", lvl, composterStateByLevel[lvl], st)
			}
		}
		if got, want := IsChiseledBookshelfBlock(st), name == "minecraft:chiseled_bookshelf"; got != want {
			t.Fatalf("state %d (%s): IsChiseledBookshelfBlock = %v, want %v", id, name, got, want)
		}
		if got, want := IsCrafterBlock(st), name == "minecraft:crafter"; got != want {
			t.Fatalf("state %d (%s): IsCrafterBlock = %v, want %v", id, name, got, want)
		}
	}

	// Verify hopperItemMaxStackSize matches DispenserItemMaxStackSize across item stack-size classes.
	items := []string{
		"minecraft:stone", "minecraft:diamond", "minecraft:carved_pumpkin",
		"minecraft:snowball", "minecraft:egg", "minecraft:ender_pearl",
		"minecraft:bucket", "minecraft:honey_bottle", "minecraft:wind_charge",
		"minecraft:oak_sign", "minecraft:white_banner",
		"minecraft:lava_bucket", "minecraft:potion", "minecraft:diamond_sword",
		"minecraft:oak_boat", "minecraft:red_shulker_box", "minecraft:music_disc_13",
	}
	for _, id := range items {
		st := world.NewNamedItemStack(id, 1)
		got := hopperItemMaxStackSize(st)
		want := DispenserItemMaxStackSize(st)
		if got != want {
			t.Fatalf("hopperItemMaxStackSize(%s) = %d, want %d", id, got, want)
		}
		// Second call hits the cached atomic fast path.
		if got2 := hopperItemMaxStackSize(st); got2 != want {
			t.Fatalf("hopperItemMaxStackSize(%s) cached = %d, want %d", id, got2, want)
		}
	}

	// Verify doubleChestPartnerPos for all 4 facings and chest families.
	_, cache := newHopperPerfServer(t)
	facings := []struct {
		face   string
		dx, dz int // left -> partner offset
	}{
		{"north", 1, 0},
		{"south", -1, 0},
		{"west", 0, -1},
		{"east", 0, 1},
	}
	for i, f := range facings {
		bx, by, bz := 10+i*6, 65, 10
		leftSt, ok1 := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
			"facing": f.face, "type": "left", "waterlogged": "false",
		})
		rightSt, ok2 := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
			"facing": f.face, "type": "right", "waterlogged": "false",
		})
		if !ok1 || !ok2 {
			t.Fatalf("failed to resolve chest states for facing %s", f.face)
		}
		cache.SetBlock(bx, by, bz, leftSt)
		cache.SetBlock(bx+f.dx, by, bz+f.dz, rightSt)

		px, py, pz, thisFirst, ok := doubleChestPartnerPos(cache, bx, by, bz, leftSt)
		if !ok || px != bx+f.dx || py != by || pz != bz+f.dz || thisFirst {
			t.Fatalf("facing %s left: got (%d,%d,%d,first=%v,ok=%v), want (%d,%d,%d,first=false,ok=true)",
				f.face, px, py, pz, thisFirst, ok, bx+f.dx, by, bz+f.dz)
		}
		px, py, pz, thisFirst, ok = doubleChestPartnerPos(cache, bx+f.dx, by, bz+f.dz, rightSt)
		if !ok || px != bx || py != by || pz != bz || !thisFirst {
			t.Fatalf("facing %s right: got (%d,%d,%d,first=%v,ok=%v), want (%d,%d,%d,first=true,ok=true)",
				f.face, px, py, pz, thisFirst, ok, bx, by, bz)
		}
	}
}

func TestHopperChainedCooldownSkipAndComparatorParity(t *testing.T) {
	srv, cache := newHopperPerfServer(t)
	dim := world.DimensionOverworld

	// 4-hopper east chain: (10,65,10) -> (11,65,10) -> (12,65,10) -> (13,65,10) facing down into chest at (13,64,10).
	// Also place a comparator reading (11,65,10) through a solid stone block at (11,65,11) -> comparator at (11,65,12) facing south!
	eastHopper := HopperBlockState("east", true)
	downHopper := HopperBlockState("down", true)
	chestSt, _ := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
		"facing": "north", "type": "single", "waterlogged": "false",
	})
	compSt, _ := world.BlockStateIDByProperties("minecraft:comparator", map[string]string{
		"facing": "north", "mode": "compare", "powered": "false",
	})
	wireSt, _ := world.BlockStateIDByProperties("minecraft:redstone_wire", map[string]string{
		"north": "side", "south": "side", "east": "none", "west": "none", "power": "0",
	})
	for i := 0; i < 3; i++ {
		cache.SetBlock(10+i, 65, 10, eastHopper)
		srv.GetOrCreateHopper(dim, 10+i, 65, 10)
	}
	cache.SetBlock(13, 65, 10, downHopper)
	srv.GetOrCreateHopper(dim, 13, 65, 10)
	cache.SetBlock(13, 64, 10, chestSt)

	// Comparator at distance 2 reading hopper (11,65,10) through solid stone at (11,65,11).
	cache.SetBlock(11, 65, 11, world.StateStone)
	cache.SetBlock(11, 65, 12, compSt)
	cache.SetBlock(11, 65, 13, wireSt)

	// Insert 1 diamond into hopper 0 at (10,65,10).
	srv.SetHopperSlotInDimension(dim, 10, 65, 10, 0, world.NewNamedItemStack("minecraft:diamond", 1))

	// Tick 1: diamond moves 10 -> 11 ONLY (chained cooldown skip prevents moving 11 -> 12 on the same tick!).
	srv.TickHoppers()
	if !srv.HopperSlotsInDimension(dim, 10, 65, 10)[0].IsEmpty() {
		t.Fatal("expected hopper 0 to be empty after tick 1")
	}
	if got := srv.HopperSlotsInDimension(dim, 11, 65, 10)[0].Count; got != 1 {
		t.Fatalf("expected hopper 1 to hold 1 diamond after tick 1 (chained cooldown skip), got %d", got)
	}
	if !srv.HopperSlotsInDimension(dim, 12, 65, 10)[0].IsEmpty() {
		t.Fatal("expected hopper 2 to remain empty on tick 1 due to chained cooldown skip")
	}
	if cd := srv.HopperTransferCooldown(dim, 11, 65, 10); cd != HopperTransferCooldownTicks {
		t.Fatalf("expected hopper 1 cooldown = %d after receiving into empty hopper, got %d", HopperTransferCooldownTicks, cd)
	}
	// Verify distance-2 comparator through solid stone block updated to signal 1!
	if power := cache.RedstonePowerAt(11, 65, 13); power != 1 {
		t.Fatalf("distance-2 comparator wire power = %d, want 1", power)
	}

	// Next 7 ticks: diamond stays in hopper 1 during its 8-tick cooldown.
	for tick := 0; tick < 7; tick++ {
		srv.TickHoppers()
	}
	if got := srv.HopperSlotsInDimension(dim, 11, 65, 10)[0].Count; got != 1 {
		t.Fatalf("expected hopper 1 to still hold diamond during 8-tick cooldown, got %d", got)
	}

	// Tick 9: moves 11 -> 12, and distance-2 comparator drops back to 0.
	srv.TickHoppers()
	if got := srv.HopperSlotsInDimension(dim, 12, 65, 10)[0].Count; got != 1 {
		t.Fatalf("expected hopper 2 to hold diamond on tick 9, got %d", got)
	}
	if power := cache.RedstonePowerAt(11, 65, 13); power != 0 {
		t.Fatalf("distance-2 comparator wire power after hopper 1 emptied = %d, want 0", power)
	}

	// Raw SetBlock redstone locking check: place redstone_block next to hopper 2 via raw SetBlock (no ApplyBlockWithUpdates).
	rsBlock, _ := world.BlockStateIDByProperties("minecraft:redstone_block", nil)
	cache.SetBlock(12, 65, 11, rsBlock)
	for tick := 0; tick < 12; tick++ {
		srv.TickHoppers()
	}
	if got := srv.HopperSlotsInDimension(dim, 12, 65, 10)[0].Count; got != 1 {
		t.Fatalf("expected hopper 2 locked by raw SetBlock redstone_block to retain diamond, got %d", got)
	}

	// Remove redstone_block via raw SetBlock -> unlocks and delivers diamond all the way to chest.
	cache.SetBlock(12, 65, 11, world.StateAir)
	for tick := 0; tick < 20; tick++ {
		srv.TickHoppers()
	}
	if got := srv.ChestSlotsInDim(dim, 13, 64, 10)[0].Count; got != 1 {
		t.Fatalf("expected diamond to arrive in chest at end of chain after unlock, got %d", got)
	}
}

func TestHopperItemSuctionChunkBoundaryAndExactEdgeParity(t *testing.T) {
	srv, cache := newHopperPerfServer(t)
	dim := world.DimensionOverworld
	st := HopperBlockState("down", true)

	// Place hoppers on positive and negative chunk borders: (15,65,15) and (-1,65,-1).
	coords := [][3]int{{15, 65, 15}, {-1, 65, -1}}
	for _, c := range coords {
		cache.SetBlock(c[0], c[1], c[2], st)
		srv.GetOrCreateHopper(dim, c[0], c[1], c[2])
	}

	// Spawn items on the exact upper integer boundary (x+1.0, y+2.05, z+1.0), which lies in the adjacent chunk!
	eid1, _ := srv.SpawnItemEntityInDimension(dim, 16.0, 67.05, 16.0, world.NewNamedItemStack("minecraft:emerald", 5))
	eid2, _ := srv.SpawnItemEntityInDimension(dim, 0.0, 65.5, 0.0, world.NewNamedItemStack("minecraft:diamond", 3))
	// Spawn items just outside the collection box -> must NOT be sucked!
	eidOut1, _ := srv.SpawnItemEntityInDimension(dim, 16.01, 66.0, 15.5, world.NewNamedItemStack("minecraft:gold_ingot", 1))
	eidOut2, _ := srv.SpawnItemEntityInDimension(dim, 15.5, 67.06, 15.5, world.NewNamedItemStack("minecraft:gold_ingot", 1))

	if moved := srv.TickHoppers(); moved != 2 {
		t.Fatalf("expected 2 boundary hoppers to suck edge items, got %d", moved)
	}
	if srv.Entities().Get(eid1) != nil || srv.Entities().Get(eid2) != nil {
		t.Fatal("expected exact-boundary items in adjacent chunk to be absorbed and removed")
	}
	if srv.Entities().Get(eidOut1) == nil || srv.Entities().Get(eidOut2) == nil {
		t.Fatal("expected out-of-bounds items to remain uncollected")
	}
	if got := srv.HopperSlotsInDimension(dim, 15, 65, 15)[0]; got.ResolvedID() != "minecraft:emerald" || got.Count != 5 {
		t.Fatalf("hopper (15,65,15) slot 0 = %+v, want 5 emerald", got)
	}
	if got := srv.HopperSlotsInDimension(dim, -1, 65, -1)[0]; got.ResolvedID() != "minecraft:diamond" || got.Count != 3 {
		t.Fatalf("hopper (-1,65,-1) slot 0 = %+v, want 3 diamond", got)
	}
}

func TestHopperConcurrentTickClickAndBlockChangeRace(t *testing.T) {
	srv, cache := newHopperPerfServer(t)
	dim := world.DimensionOverworld

	chestSt, _ := world.BlockStateIDByProperties("minecraft:chest", map[string]string{
		"facing": "north", "type": "single", "waterlogged": "false",
	})
	furnaceSt, _ := world.BlockStateIDByProperties("minecraft:furnace", map[string]string{
		"facing": "north", "lit": "false",
	})
	rsBlock, _ := world.BlockStateIDByProperties("minecraft:redstone_block", nil)
	eastHopper := HopperBlockState("east", true)
	downHopper := HopperBlockState("down", true)

	// Build a mixed network: 8-hopper chain -> chest, plus furnace + hoppers, plus hopper minecart.
	for i := 0; i < 8; i++ {
		cache.SetBlock(10+i, 65, 10, eastHopper)
		srv.SetHopperSlotInDimension(dim, 10+i, 65, 10, 0, world.NewNamedItemStack("minecraft:cobblestone", 16))
	}
	cache.SetBlock(18, 65, 10, chestSt)
	cache.SetBlock(10, 65, 14, furnaceSt)
	cache.SetBlock(10, 66, 14, downHopper)
	cache.SetBlock(10, 64, 14, downHopper)
	srv.SetHopperSlotInDimension(dim, 10, 66, 14, 0, world.NewNamedItemStack("minecraft:raw_iron", 16))
	srv.GetOrCreateHopper(dim, 10, 64, 14)
	srv.SetFurnaceSlot(10, 65, 14, world.FurnaceSlotOutput, world.NewNamedItemStack("minecraft:iron_ingot", 16))

	cartID := srv.Entities().Add(&world.Entity{
		Dimension: dim,
		TypeName:  EntityTypeHopperMinecart,
		X:         18.5,
		Y:         64.0,
		Z:         10.5,
	})
	srv.ensureVehicleState(cartID)

	noopSend := func(int32, []byte) error { return nil }
	sess, err := srv.RegisterPlayer(Profile{Name: "HopperClicker", UUID: OfflineUUID("HopperClicker")}, noopSend)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	cid, err := srv.OpenHopper(sess, 10, 65, 10)
	if err != nil {
		t.Fatalf("OpenHopper: %v", err)
	}
	openState := &OpenContainerState{
		ContainerID: cid,
		MenuType:    HopperBlockMenuType,
		BlockX:      10,
		BlockY:      65,
		BlockZ:      10,
	}

	const iters = 80
	var wg sync.WaitGroup
	wg.Add(5)

	// Goroutine 1 & 2: concurrent TickHoppers calls (stresses sync.Pool, hs.cachedKeys, entity index, chunk flush).
	for g := 0; g < 2; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				srv.TickHoppers()
			}
		}()
	}

	// Goroutine 3: concurrent container clicks & slot mutations + hopper add/remove.
	go func() {
		defer wg.Done()
		cobble := world.NewNamedItemStack("minecraft:cobblestone", 8)
		for i := 0; i < iters; i++ {
			_ = srv.HandleHopperClick(sess, openState, i%HopperBlockSlotCount, 0, ContainerInputPickup)
			srv.SetHopperSlotInDimension(dim, 10, 65, 10, 0, cobble)
			_, _ = srv.HopperAt(dim, 11, 65, 10)
			if i%5 == 0 {
				srv.GetOrCreateHopper(dim, 30, 65, 30)
			} else if i%5 == 3 {
				srv.RemoveHopper(dim, 30, 65, 30)
			}
		}
	}()

	// Goroutine 4: concurrent redstone block locking/unlocking and block edits.
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			if i%2 == 0 {
				cache.ApplyBlockWithUpdates(12, 65, 11, rsBlock)
			} else {
				cache.ApplyBlockWithUpdates(12, 65, 11, world.StateAir)
			}
		}
	}()

	// Goroutine 5: concurrent item entity spawns and hopper minecart ticks.
	go func() {
		defer wg.Done()
		em := world.NewNamedItemStack("minecraft:emerald", 1)
		for i := 0; i < iters; i++ {
			if i%4 == 0 {
				srv.SpawnItemEntityInDimension(dim, 14.5, 66.2, 10.5, em)
			}
			srv.TickHopperMinecartTransfer(cartID, dim, 18.5, 64.0, 10.5)
		}
	}()

	wg.Wait()
}
