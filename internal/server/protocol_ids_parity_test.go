package server

import (
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func TestServerProtocol775PacketIDParity(t *testing.T) {
	checks := []struct {
		name string
		got  int32
		want int32
		hex  int32
	}{
		{"PlaySetPassengersCB", PlaySetPassengersCB, protocol.PlaySetPassengers, 0x6b},
		{"PlayMapItemDataCB", PlayMapItemDataCB, protocol.PlayMapItemData, 0x33},
		{"PlayStopSoundCB", PlayStopSoundCB, protocol.PlayStopSound, 0x77},
		{"PlaySignUpdateSB", PlaySignUpdateSB, protocol.PlaySignUpdate, 0x3d},
		{"PlayBlockEntityDataCB", PlayBlockEntityDataCB, protocol.PlayBlockEntityData, 0x06},
		{"PlayOpenSignEditorCB", PlayOpenSignEditorCB, protocol.PlayOpenSignEditor, 0x3c},
		{"PlayTransferCB", PlayTransferCB, protocol.PlayTransfer, 0x81},
		{"PlayUpdateAttributesCB", PlayUpdateAttributesCB, protocol.PlayUpdateAttributes, 0x83},
		{"PlayChangeDifficultyCB", PlayChangeDifficultyCB, protocol.PlayChangeDifficulty, 0x0a},
	}
	for _, tc := range checks {
		if tc.got != tc.want || tc.got != tc.hex {
			t.Errorf("%s = %#x, want protocol constant %#x (%#x)", tc.name, tc.got, tc.want, tc.hex)
		}
	}
}

func TestWorkstationSneakPlaceBypass(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	session, err := srv.RegisterPlayer(Profile{Name: "Builder", UUID: OfflineUUID("Builder")}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(session, 8.5, 65, 8.5, 0, 0, true)
	cache := srv.Chunks()

	workstations := []struct {
		name  string
		block string
		props map[string]string
	}{
		{"enchanting_table", "minecraft:enchanting_table", nil},
		{"anvil", "minecraft:anvil", map[string]string{"facing": "north"}},
		{"grindstone", "minecraft:grindstone", map[string]string{"face": "floor", "facing": "north"}},
		{"brewing_stand", "minecraft:brewing_stand", nil},
		{"cartography_table", "minecraft:cartography_table", nil},
		{"loom", "minecraft:loom", map[string]string{"facing": "north"}},
		{"stonecutter", "minecraft:stonecutter", map[string]string{"facing": "north"}},
		{"smithing_table", "minecraft:smithing_table", nil},
		{"beacon", "minecraft:beacon", nil},
		{"bed", "minecraft:red_bed", map[string]string{"facing": "north", "occupied": "false", "part": "foot"}},
		{"respawn_anchor", "minecraft:respawn_anchor", map[string]string{"charges": "1"}},
	}

	torch := world.NewNamedItemStack("minecraft:torch", 16)
	x, y, z := 10, 65, 10

	for _, ws := range workstations {
		t.Run(ws.name, func(t *testing.T) {
			st, ok := world.BlockStateByName(ws.block, ws.props)
			if !ok {
				t.Fatalf("BlockStateByName(%s) failed", ws.block)
			}
			cache.SetBlock(x, y, z, st)
			_ = srv.CloseContainer(session, 0, false)

			// 1. Sneaking with main-hand item must bypass opening/interacting so block placement can proceed.
			session.SetSneaking(true)
			session.SetInventorySlot(session.HeldInventorySlot(), torch)
			session.SetInventorySlot(OffHandContainerSlot, world.ItemStack{})
			opened, cid, err := srv.InteractBlock(session, x, y, z)
			if err != nil {
				t.Fatalf("InteractBlock(sneaking+mainhand): %v", err)
			}
			if opened || cid != 0 {
				t.Fatalf("InteractBlock(sneaking+mainhand) on %s = (opened=%v, cid=%d), want (false, 0)", ws.name, opened, cid)
			}

			// 2. Sneaking with off-hand item (empty main hand) must also bypass opening/interacting.
			session.SetInventorySlot(session.HeldInventorySlot(), world.ItemStack{})
			session.SetInventorySlot(OffHandContainerSlot, torch)
			opened, cid, err = srv.InteractBlockWithHand(session, world.DimensionOverworld, x, y, z, 1, int(HandOffHand))
			if err != nil {
				t.Fatalf("InteractBlockWithHand(sneaking+offhand): %v", err)
			}
			if opened || cid != 0 {
				t.Fatalf("InteractBlockWithHand(sneaking+offhand) on %s = (opened=%v, cid=%d), want (false, 0)", ws.name, opened, cid)
			}

			// 3. Sneaking with BOTH hands empty still interacts/opens normally (vanilla parity).
			session.SetInventorySlot(session.HeldInventorySlot(), world.ItemStack{})
			session.SetInventorySlot(OffHandContainerSlot, world.ItemStack{})
			// Keep bed/respawn_anchor in safe dimension check; for workstations, open screen.
			if ws.name != "respawn_anchor" {
				opened, _, err = srv.InteractBlock(session, x, y, z)
				if err != nil {
					t.Fatalf("InteractBlock(sneaking+empty): %v", err)
				}
				if !opened {
					t.Fatalf("InteractBlock(sneaking+empty) on %s = false, want true", ws.name)
				}
				_ = srv.CloseContainer(session, 0, false)
			}
		})
	}
}

func TestInteractBlockWithHandOffHandParity(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	session, err := srv.RegisterPlayer(Profile{Name: "Lefty", UUID: OfflineUUID("Lefty")}, func(int32, []byte) error { return nil })
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)
	srv.SetPlayerTransform(session, 10.5, 65, 10.5, 0, 0, true)
	session.SetSneaking(false)
	cache := srv.Chunks()

	clearHands := func() {
		session.SetInventorySlot(session.HeldInventorySlot(), world.ItemStack{})
		session.SetInventorySlot(OffHandContainerSlot, world.ItemStack{})
	}

	// 1. Cauldron: fill empty cauldron with water_bucket held in off-hand.
	t.Run("cauldron", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:cauldron", nil)
		if !ok {
			t.Fatal("missing minecraft:cauldron")
		}
		cache.SetBlock(11, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:water_bucket", 1))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 11, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(cauldron, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if got := world.BlockName(cache.GetBlock(11, 65, 10)); got != "minecraft:water_cauldron" {
			t.Fatalf("cauldron block = %q, want minecraft:water_cauldron", got)
		}
		if got := session.InventorySlot(OffHandContainerSlot).ResolvedID(); got != "minecraft:bucket" {
			t.Fatalf("off-hand item after filling cauldron = %q, want minecraft:bucket", got)
		}
	})

	// 2. Flower pot: plant poppy from off-hand.
	t.Run("flower_pot", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:flower_pot", nil)
		if !ok {
			t.Fatal("missing minecraft:flower_pot")
		}
		cache.SetBlock(12, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:poppy", 2))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 12, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(flower_pot, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if got := world.BlockName(cache.GetBlock(12, 65, 10)); got != "minecraft:potted_poppy" {
			t.Fatalf("flower_pot block = %q, want minecraft:potted_poppy", got)
		}
		if got := session.InventorySlot(OffHandContainerSlot).Count; got != 1 {
			t.Fatalf("off-hand poppy count = %d, want 1", got)
		}
	})

	// 3. Composter: compost cake (100% chance) from off-hand.
	t.Run("composter", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:composter", map[string]string{"level": "0"})
		if !ok {
			t.Fatal("missing minecraft:composter")
		}
		cache.SetBlock(13, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:cake", 2))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 13, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(composter, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if got := session.InventorySlot(OffHandContainerSlot).Count; got != 1 {
			t.Fatalf("off-hand cake count = %d, want 1", got)
		}
	})

	// 4. Campfire: place raw_beef from off-hand.
	t.Run("campfire", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:campfire", map[string]string{"facing": "north", "lit": "true", "signal_fire": "false", "waterlogged": "false"})
		if !ok {
			t.Fatal("missing minecraft:campfire")
		}
		cache.SetBlock(14, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:beef", 2))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 14, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(campfire, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if got := session.InventorySlot(OffHandContainerSlot).Count; got != 1 {
			t.Fatalf("off-hand beef count = %d, want 1", got)
		}
	})

	// 5. Lectern: place written_book from off-hand.
	t.Run("lectern", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:lectern", map[string]string{"facing": "north", "has_book": "false", "powered": "false"})
		if !ok {
			t.Fatal("missing minecraft:lectern")
		}
		cache.SetBlock(15, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:written_book", 1))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 15, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(lectern, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if !session.InventorySlot(OffHandContainerSlot).IsEmpty() {
			t.Fatalf("expected off-hand written_book to be placed on lectern, got %+v", session.InventorySlot(OffHandContainerSlot))
		}
	})

	// 6. Sign: wax sign with honeycomb from off-hand.
	t.Run("sign", func(t *testing.T) {
		clearHands()
		st, ok := world.BlockStateByName("minecraft:oak_sign", map[string]string{"rotation": "0", "waterlogged": "false"})
		if !ok {
			t.Fatal("missing minecraft:oak_sign")
		}
		cache.SetBlock(16, 65, 10, st)
		srv.OnSignPlaced(session, 16, 65, 10, true)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:honeycomb", 2))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionOverworld, 16, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(sign, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		signData, ok := srv.GetSignAt(world.DimensionOverworld, 16, 65, 10)
		if !ok || !signData.IsWaxed {
			t.Fatalf("expected sign to be waxed via off-hand honeycomb, got ok=%v waxed=%v", ok, signData.IsWaxed)
		}
		if got := session.InventorySlot(OffHandContainerSlot).Count; got != 1 {
			t.Fatalf("off-hand honeycomb count = %d, want 1", got)
		}
	})

	// 7. Respawn anchor: charge with glowstone from off-hand in the Nether.
	t.Run("respawn_anchor", func(t *testing.T) {
		clearHands()
		_ = srv.ChangePlayerDimension(session, world.DimensionNether, 10.5, 65, 10.5, 0, 0)
		netherCache := srv.DimensionChunks(world.DimensionNether)
		st, ok := world.BlockStateByName("minecraft:respawn_anchor", map[string]string{"charges": "0"})
		if !ok {
			t.Fatal("missing minecraft:respawn_anchor")
		}
		netherCache.SetBlock(17, 65, 10, st)
		session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:glowstone", 3))
		handled, _, err := srv.InteractBlockWithHand(session, world.DimensionNether, 17, 65, 10, 1, int(HandOffHand))
		if err != nil || !handled {
			t.Fatalf("InteractBlockWithHand(respawn_anchor, offhand) = (%v, %v), want (true, nil)", handled, err)
		}
		if charges := RespawnAnchorCharges(netherCache.GetBlock(17, 65, 10)); charges != 1 {
			t.Fatalf("respawn_anchor charges = %d, want 1", charges)
		}
		if got := session.InventorySlot(OffHandContainerSlot).Count; got != 2 {
			t.Fatalf("off-hand glowstone count = %d, want 2", got)
		}
	})
}
