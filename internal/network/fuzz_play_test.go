package network

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func FuzzPlayCreativeAndContainerDecoders(f *testing.F) {
	stoneID, _ := world.ItemNameToID("minecraft:stone")
	if stoneID <= 0 {
		stoneID = 1
	}

	// Valid creative slot seeds: compact, clear, drop (-1), with components.
	f.Add([]byte{})
	f.Add(protocol.NewWriter(16).Uint16(36).VarInt(32).VarInt(stoneID).Bytes())
	f.Add(protocol.NewWriter(8).Uint16(36).VarInt(0).Bytes())
	f.Add(server.EncodeCreativeSlotPacket(-1, world.NewItemStack(stoneID, 8), server.ItemMeta{}, server.ArmorTrim{}, ""))
	f.Add(server.EncodeCreativeSlotPacket(
		37,
		world.NewItemStack(stoneID, 1),
		server.ItemMeta{Damage: 2, CustomName: "FuzzStone", Enchantments: map[string]int{"minecraft:unbreaking": 3}},
		server.ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:ward"},
		"",
	))

	// Creative DoS / boundary seeds: bad slot, huge count, inflated component counts, NBT bomb.
	negSlot999 := int16(-999)
	f.Add(protocol.NewWriter(16).Uint16(uint16(negSlot999)).VarInt(1).VarInt(stoneID).Bytes())
	f.Add(protocol.NewWriter(16).Uint16(36).VarInt(9999).VarInt(stoneID).Bytes())
	f.Add(protocol.NewWriter(24).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(100000).VarInt(0).Bytes())
	f.Add(protocol.NewWriter(32).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentEnchantmentsID).VarInt(100000).Bytes())
	var nbtBomb bytes.Buffer
	nbtBomb.Write(protocol.NewWriter(24).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentCustomNameID).Bytes())
	nbtBomb.Write([]byte{0x0a, 0x07, 0x00, 0x01, 'b', 0x01, 0x00, 0x00, 0x00})
	f.Add(nbtBomb.Bytes())

	// Valid & malformed ContainerClick seeds.
	f.Add(server.EncodeContainerClickPacket(server.ContainerClick{
		ContainerID: 0,
		StateID:     1,
		Slot:        36,
		Button:      0,
		Mode:        0,
		ChangedSlots: map[int]server.HashedStack{
			36: {Present: true, ItemID: stoneID, Count: 1},
		},
	}))
	f.Add(protocol.NewWriter(24).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(0).VarInt(128).Bytes())
	f.Add(protocol.NewWriter(32).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(0).VarInt(1).Uint16(36).Bool(true).VarInt(stoneID).VarInt(1).VarInt(256).Bytes())
	f.Add(protocol.NewWriter(16).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(99).Bytes())

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128*1024 {
			return
		}
		if err := validateCreativeSlotPayload(data); err == nil {
			r := protocol.NewReader(data)
			if _, err := r.Uint16(); err != nil {
				t.Fatalf("validated creative slot failed Uint16: %v", err)
			}
			if _, err := server.DecodeCreativeSlotItemStack(r); err != nil {
				t.Fatalf("validated creative slot failed DecodeCreativeSlotItemStack: %v", err)
			}
		}
		if err := validateContainerClickPayload(data); err == nil {
			if _, err := server.DecodeContainerClickPacket(protocol.NewReader(data)); err != nil {
				t.Fatalf("validated container click failed DecodeContainerClickPacket: %v", err)
			}
		}
	})
}

func FuzzPlayBookSignRenameTradeDecoders(f *testing.F) {
	title := "My Book"
	f.Add([]byte{})
	f.Add(server.EncodeEditBookPacket(0, []string{"Page 1", "Page 2"}, nil))
	f.Add(server.EncodeEditBookPacket(0, []string{"Signed page"}, &title))
	// Inflated page count on truncated EditBook.
	f.Add(protocol.NewWriter(8).VarInt(0).VarInt(100).Bytes())

	// Valid & malformed SignUpdate.
	f.Add(protocol.NewWriter(64).Position(10, 64, 10).Bool(true).String("L1").String("L2").String("L3").String("L4").Bytes())
	f.Add(protocol.NewWriter(64).Position(33_000_000, 64, 0).Bool(true).String("oob").String("").String("").String("").Bytes())

	// Valid & malformed RenameItem, SelectTrade, PickItem, PlaceRecipe.
	f.Add(protocol.NewWriter(32).String("Renamed Sword").Bytes())
	f.Add(protocol.NewWriter(8).VarInt(0).Bytes())
	f.Add(protocol.NewWriter(8).VarInt(-1).Bytes())
	f.Add(protocol.NewWriter(16).Position(1, 64, 1).Bool(true).Bytes())
	f.Add(protocol.NewWriter(16).VarInt(42).Bool(false).Bytes())
	f.Add(protocol.NewWriter(16).VarInt(0).VarInt(7).Bool(true).Bytes())

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128*1024 {
			return
		}
		if err := validateEditBookPayload(data); err == nil {
			if _, _, _, err := server.DecodeEditBookPacket(protocol.NewReader(data)); err != nil {
				t.Fatalf("validated edit_book failed DecodeEditBookPacket: %v", err)
			}
		}
		if err := validateSignUpdatePayload(data); err == nil {
			if _, _, _, _, _, err := server.DecodeSignUpdatePacket(protocol.NewReader(data)); err != nil {
				t.Fatalf("validated sign_update failed DecodeSignUpdatePacket: %v", err)
			}
		}
		_, _ = validateRenameItemPayload(data)
		_ = validateSelectTradePayload(data)
		_ = validatePickItemFromBlockPayload(data)
		_ = validatePickItemFromEntityPayload(data)
		_, _, _, _ = validatePlaceRecipePayload(data)
	})
}

func FuzzPlayBlockEntityAndCommandDecoders(f *testing.F) {
	f.Add([]byte{})
	// SetCommandBlock
	f.Add(protocol.NewWriter(32).Position(1, 64, 1).String("say hi").VarInt(0).Byte(0x01).Bytes())
	// SetCommandMinecart
	f.Add(protocol.NewWriter(32).VarInt(5).String("say cart").Bool(true).Bytes())
	// SetStructureBlock (valid & NaN integrity)
	f.Add(protocol.NewWriter(64).Position(0, 64, 0).VarInt(0).VarInt(0).String("test:struct").
		Byte(0).Byte(1).Byte(0).Byte(4).Byte(4).Byte(4).
		VarInt(0).VarInt(0).String("").Float32(1.0).VarLong(0).Byte(0).Bytes())
	f.Add(protocol.NewWriter(64).Position(0, 64, 0).VarInt(0).VarInt(0).String("test:nan").
		Byte(0).Byte(1).Byte(0).Byte(4).Byte(4).Byte(4).
		VarInt(0).VarInt(0).String("").Float32(float32(math.NaN())).VarLong(0).Byte(0).Bytes())
	// SetJigsawBlock & JigsawGenerate
	f.Add(protocol.NewWriter(64).Position(0, 64, 0).String("n").String("t").String("p").String("minecraft:air").String("rollable").VarInt(0).VarInt(0).Bytes())
	f.Add(protocol.NewWriter(16).Position(0, 64, 0).VarInt(5).Bool(true).Bytes())
	// CommandTree / Suggestions / ShowDialog DoS seeds
	f.Add(protocol.NewWriter(8).VarInt(65536).Bytes())
	f.Add(protocol.NewWriter(16).VarInt(1).VarInt(0).VarInt(1).VarInt(4096).Bytes())
	f.Add(protocol.NewWriter(64).VarInt(1).String(strings.Repeat("a", 32)).Bytes())
	f.Add(append(protocol.NewWriter(4).VarInt(0).Bytes(), nbt.Marshal(&nbt.Compound{})...))
	f.Add([]byte{0x00, 0x0a, 0x07, 0x00, 0x01, 'b', 0x01, 0x00, 0x00, 0x00})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		_, _ = DecodeSetCommandBlockPacket(protocol.NewReader(data))
		_, _ = DecodeSetCommandMinecartPacket(protocol.NewReader(data))
		_, _ = DecodeSetStructureBlockPacket(protocol.NewReader(data))
		_, _ = DecodeSetJigsawBlockPacket(protocol.NewReader(data))
		_, _ = DecodeJigsawGeneratePacket(protocol.NewReader(data))
		_, _, _ = DecodeCommandTreePacket(data)
		_, _, _ = DecodeCommandSuggestionSBPacket(protocol.NewReader(data))
		_, _, _, _, _ = DecodeCommandSuggestionsPacket(protocol.NewReader(data))
		_, _, _, _ = DecodeShowDialogPacket(data)
	})
}
