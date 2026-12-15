package containers_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/server/containers"
	"regionio/internal/server/itemmeta"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

func init() {
	if data, err := os.ReadFile(filepath.Join("..", "recipe_data.zip")); err == nil && len(data) > 0 {
		recipes.SetDefaultRecipeData(data)
		_ = recipes.DefaultRecipeBook()
	}
}

func TestOpenScreenAndHorseScreenCodecs(t *testing.T) {
	body := containers.EncodeOpenScreen(7, 2, "Chest")
	cid, menuType, title, err := containers.DecodeOpenScreen(protocol.NewReader(body))
	if err != nil {
		t.Fatalf("DecodeOpenScreen: %v", err)
	}
	if cid != 7 || menuType != 2 || title.PlainText() != "Chest" {
		t.Fatalf("unexpected open_screen decoded: cid=%d menu=%d title=%q", cid, menuType, title.PlainText())
	}

	compBody := containers.EncodeOpenScreenComponent(9, 14, itemmeta.ChatComponent{Translate: "container.furnace"})
	cid, menuType, title, err = containers.DecodeOpenScreen(protocol.NewReader(compBody))
	if err != nil || cid != 9 || menuType != 14 || title.Translate != "container.furnace" {
		t.Fatalf("DecodeOpenScreen(component) mismatch: cid=%d menu=%d title=%+v err=%v", cid, menuType, title, err)
	}

	hBody := containers.EncodeHorseScreenOpen(5, 3, 4242)
	hcid, cols, eid, err := containers.DecodeHorseScreenOpen(protocol.NewReader(hBody))
	if err != nil || hcid != 5 || cols != 3 || eid != 4242 {
		t.Fatalf("DecodeHorseScreenOpen mismatch: %d %d %d err=%v", hcid, cols, eid, err)
	}

	cursorBody := containers.EncodeSetCursorItemPacket(world.NewNamedItemStack("minecraft:diamond", 3))
	cursorSt, err := containers.DecodeSetCursorItemPacket(protocol.NewReader(cursorBody))
	if err != nil || cursorSt.Count != 3 {
		t.Fatalf("DecodeSetCursorItemPacket mismatch: %+v err=%v", cursorSt, err)
	}

	invBody := containers.EncodeSetPlayerInventoryPacket(12, world.NewNamedItemStack("minecraft:stone", 16))
	sl, invSt, err := containers.DecodeSetPlayerInventoryPacket(protocol.NewReader(invBody))
	if err != nil || sl != 12 || invSt.Count != 16 {
		t.Fatalf("DecodeSetPlayerInventoryPacket mismatch: sl=%d st=%+v err=%v", sl, invSt, err)
	}
}

func TestContainerClickAndHashedStackRoundTrip(t *testing.T) {
	sword := containers.SlotData{
		Stack: world.NewNamedItemStack("minecraft:diamond_sword", 1),
		Meta: itemmeta.ItemMeta{
			Damage:       12,
			CustomName:   "Excalibur",
			RepairCost:   3,
			Enchantments: map[string]int{"minecraft:sharpness": 5},
			CanBreak:     []string{"minecraft:cobweb"},
		},
	}
	hs := sword.ToHashedStack()
	if !hs.Present || hs.Count != 1 || len(hs.Components.Added) != 5 {
		t.Fatalf("unexpected HashedStack: %+v", hs)
	}
	if !hs.Matches(sword.Clone().ToHashedStack()) {
		t.Fatalf("identical SlotData hashes must match")
	}

	click := containers.ContainerClick{
		ContainerID: 3,
		StateID:     11,
		Slot:        14,
		Button:      0,
		Mode:        0,
		ChangedSlots: map[int]containers.HashedStack{
			14: hs,
			15: {},
		},
		Carried:           hs.WithCount1(),
		HasWirePrediction: true,
	}
	raw := containers.EncodeContainerClickPacket(click)
	got, err := containers.DecodeContainerClickPacket(protocol.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeContainerClickPacket: %v", err)
	}
	if got.ContainerID != 3 || got.StateID != 11 || got.Slot != 14 || !got.HasWirePrediction {
		t.Fatalf("click metadata mismatch: %+v", got)
	}
	if !got.ChangedSlots[14].Matches(hs) || !got.ChangedSlots[15].Matches(containers.HashedStack{}) || !got.Carried.Matches(hs.WithCount1()) {
		t.Fatalf("click hashed stacks mismatch: %+v", got)
	}

	// Reject out-of-range changedSlots count (>128).
	bad := protocol.NewWriter(16)
	bad.VarInt(0)
	bad.VarInt(1)
	bad.Uint16(0)
	bad.Byte(0)
	bad.VarInt(0)
	bad.VarInt(129)
	if _, err := containers.DecodeContainerClickPacket(protocol.NewReader(bad.Bytes())); err == nil {
		t.Fatalf("expected error for changedSlots > 128")
	}
}

func TestSlotDataCloneEqualityAndProtocolEncodingRace(t *testing.T) {
	enchantIdx := func(id string) (int32, bool) {
		if id == "minecraft:sharpness" {
			return 24, true
		}
		return 0, false
	}
	potionSlot := containers.SlotData{
		Stack:  world.NewNamedItemStack("minecraft:potion", 1),
		Potion: recipes.PotionSwiftness,
	}
	fwSlot := containers.SlotData{
		Stack: world.NewNamedItemStack(itemmeta.FireworkRocketItemID, 4),
		Fireworks: &itemmeta.FireworksComponent{
			FlightDuration: 2,
			Explosions:     []itemmeta.FireworkExplosion{{Shape: itemmeta.FireworkShapeBurst, Colors: []int32{0xFF0000}}},
		},
	}
	lt := world.NewLodestoneTracker(world.DimensionOverworld, 100, 64, -50, true)
	compassSlot := containers.SlotData{
		Stack:     world.NewNamedItemStack(itemmeta.CompassItemID, 1),
		Lodestone: &lt,
	}
	bundleSlot := containers.SlotData{
		Stack:  world.NewNamedItemStack(itemmeta.BundleItemID, 1),
		Bundle: []world.ItemStack{world.NewNamedItemStack("minecraft:stone", 8)},
	}
	slots := []containers.SlotData{potionSlot, fwSlot, compassSlot, bundleSlot}

	if !potionSlot.HasCustomComponents() || !potionSlot.SameItemSameComponents(potionSlot.Clone()) {
		t.Fatalf("potionSlot component equality failed")
	}
	if fwSlot.WithCount(2).Stack.Count != 2 || fwSlot.Stack.Count != 4 {
		t.Fatalf("WithCount mutated original SlotData")
	}

	// Concurrent encoding and hashing under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 64; i++ {
				pkt := containers.EncodeContainerContentFromSlotData(1, int32(i), slots, potionSlot, enchantIdx)
				if len(pkt) == 0 {
					t.Errorf("empty container content packet")
				}
				_ = containers.EncodeContainerSlotFromSlotData(1, int32(i), 0, fwSlot, enchantIdx)
				_ = containers.EncodeSetCursorItemFromSlotData(compassSlot, enchantIdx)
				for _, sl := range slots {
					_ = sl.ToHashedStack()
				}
			}
		}()
	}
	wg.Wait()
}
