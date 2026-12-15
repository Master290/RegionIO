package network

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestPlayCreativeSlotValidationAndBypassProtection(t *testing.T) {
	stoneID, ok := world.ItemNameToID("minecraft:stone")
	if !ok || stoneID <= 0 {
		t.Fatal("missing minecraft:stone item ID")
	}

	// 1. Valid creative slot payloads (compact, clear, drop, with components).
	validPayloads := [][]byte{
		protocol.NewWriter(16).Uint16(36).VarInt(32).VarInt(stoneID).Bytes(),
		protocol.NewWriter(8).Uint16(36).VarInt(0).Bytes(),
		server.EncodeCreativeSlotPacket(-1, world.NewItemStack(stoneID, 16), server.ItemMeta{}, server.ArmorTrim{}, ""),
		server.EncodeCreativeSlotPacket(
			37,
			world.NewItemStack(stoneID, 1),
			server.ItemMeta{Damage: 2, CustomName: "ValidName", Enchantments: map[string]int{"minecraft:unbreaking": 3}},
			server.ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:ward"},
			"",
		),
	}
	for i, p := range validPayloads {
		if err := validateCreativeSlotPayload(p); err != nil {
			t.Fatalf("valid payload #%d unexpectedly failed: %v", i, err)
		}
	}

	// 2. Oversized creative payload (>64 KiB) rejected.
	if err := validateCreativeSlotPayload(make([]byte, maxCreativeSlotPacketBytes+1)); !errors.Is(err, ErrPlayPayloadTooLarge) {
		t.Fatalf("oversized creative slot = %v, want ErrPlayPayloadTooLarge", err)
	}

	// 3. Invalid slot / count / itemID / inflated component counts / NBT bombs rejected.
	var customNameBomb bytes.Buffer
	customNameBomb.Write(protocol.NewWriter(24).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentCustomNameID).Bytes())
	customNameBomb.Write([]byte{0x0a, 0x07, 0x00, 0x01, 'b', 0x01, 0x00, 0x00, 0x00}) // 16 MiB byte array

	var writtenBookBomb bytes.Buffer
	wbHdr := protocol.NewWriter(64).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).
		VarInt(server.DataComponentWrittenBookContent).
		String("Title").Bool(false).String("Author").VarInt(0).VarInt(1)
	writtenBookBomb.Write(wbHdr.Bytes())
	writtenBookBomb.Write([]byte{0x0a, 0x07, 0x00, 0x01, 'b', 0x01, 0x00, 0x00, 0x00})

	negSlot999 := int16(-999)
	badCases := []struct {
		name string
		data []byte
	}{
		{"invalid_neg_slot", protocol.NewWriter(16).Uint16(uint16(negSlot999)).VarInt(1).VarInt(stoneID).Bytes()},
		{"invalid_high_slot", protocol.NewWriter(16).Uint16(500).VarInt(1).VarInt(stoneID).Bytes()},
		{"count_over_64", protocol.NewWriter(16).Uint16(36).VarInt(65).VarInt(stoneID).Bytes()},
		{"negative_count", protocol.NewWriter(16).Uint16(36).VarInt(-1).VarInt(stoneID).Bytes()},
		{"trailing_on_empty", protocol.NewWriter(16).Uint16(36).VarInt(0).Byte(0x01).Bytes()},
		{"unknown_item_id", protocol.NewWriter(16).Uint16(36).VarInt(1).VarInt(9999999).Bytes()},
		{"negative_item_id", protocol.NewWriter(16).Uint16(36).VarInt(1).VarInt(-5).Bytes()},
		{"inflated_added_components", protocol.NewWriter(24).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(64).VarInt(0).Bytes()},
		{"excessive_added_components", protocol.NewWriter(24).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(65).VarInt(0).Bytes()},
		{"inflated_enchantment_count", protocol.NewWriter(32).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentEnchantmentsID).VarInt(64).Bytes()},
		{"enchantment_level_over_255", protocol.NewWriter(32).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentEnchantmentsID).VarInt(1).VarInt(0).VarInt(999).Bytes()},
		{"negative_damage", protocol.NewWriter(32).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentDamageID).VarInt(-10).Bytes()},
		{"inflated_bundle_items", protocol.NewWriter(32).Uint16(36).VarInt(1).VarInt(stoneID).VarInt(1).VarInt(0).VarInt(server.DataComponentBundleContents).VarInt(64).Bytes()},
		{"custom_name_nbt_bomb", customNameBomb.Bytes()},
		{"written_book_nbt_bomb", writtenBookBomb.Bytes()},
	}
	for _, tc := range badCases {
		if err := validateCreativeSlotPayload(tc.data); err == nil {
			t.Errorf("validateCreativeSlotPayload(%s) succeeded, want error", tc.name)
		}
	}

	// 4. Survival player sending huge creative payload is ignored early without decoding.
	h, srv, sess, _ := newVanillaPlaceInteractHarness(t)
	_ = srv.SetPlayerGameMode(sess, server.GameModeSurvival)
	hugeMalformed := make([]byte, maxCreativeSlotPacketBytes+1024)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySetCreativeSlot, Data: hugeMalformed}); err != nil {
		t.Fatalf("Survival PlaySetCreativeSlot = %v, want nil (early ignore)", err)
	}
	// In Creative mode, the same oversized packet must be rejected.
	_ = srv.SetPlayerGameMode(sess, server.GameModeCreative)
	if err := h.handlePlay(protocol.Packet{ID: protocol.PlaySetCreativeSlot, Data: hugeMalformed}); !errors.Is(err, ErrPlayPayloadTooLarge) {
		t.Fatalf("Creative oversized PlaySetCreativeSlot = %v, want ErrPlayPayloadTooLarge", err)
	}
}

func TestPlayContainerClickAndEditValidators(t *testing.T) {
	stoneID, _ := world.ItemNameToID("minecraft:stone")
	if stoneID <= 0 {
		stoneID = 1
	}

	// ContainerClick valid (with & without wire prediction).
	if err := validateContainerClickPayload(protocol.NewWriter(16).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(0).Bytes()); err != nil {
		t.Fatalf("valid short ContainerClick failed: %v", err)
	}
	validClick := server.EncodeContainerClickPacket(server.ContainerClick{
		ContainerID: 0, StateID: 1, Slot: 36, Button: 0, Mode: 0,
		ChangedSlots: map[int]server.HashedStack{36: {Present: true, ItemID: stoneID, Count: 1}},
	})
	if err := validateContainerClickPayload(validClick); err != nil {
		t.Fatalf("valid full ContainerClick failed: %v", err)
	}
	// ContainerClick invalid cases.
	negSlot50 := int16(-50)
	badClicks := [][]byte{
		make([]byte, maxContainerClickPacketBytes+1),
		protocol.NewWriter(16).VarInt(-1).VarInt(1).Uint16(36).Byte(0).VarInt(0).Bytes(),
		protocol.NewWriter(16).VarInt(0).VarInt(1).Uint16(uint16(negSlot50)).Byte(0).VarInt(0).Bytes(),
		protocol.NewWriter(16).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(7).Bytes(),
		protocol.NewWriter(24).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(0).VarInt(128).Bytes(), // inflated changedSlots
		protocol.NewWriter(32).VarInt(0).VarInt(1).Uint16(36).Byte(0).VarInt(0).VarInt(1).Uint16(36).Bool(true).VarInt(stoneID).VarInt(1).VarInt(256).Bytes(), // inflated patch
		append(append([]byte(nil), validClick...), 0xFF), // trailing byte
	}
	for i, p := range badClicks {
		if err := validateContainerClickPayload(p); err == nil {
			t.Errorf("bad ContainerClick #%d succeeded, want error", i)
		}
	}

	// EditBook: inflated page count, too-long page/title, trailing byte, oversized.
	if err := validateEditBookPayload(protocol.NewWriter(8).VarInt(0).VarInt(100).Bytes()); err == nil {
		t.Error("EditBook inflated page count succeeded")
	}
	if err := validateEditBookPayload(server.EncodeEditBookPacket(0, []string{strings.Repeat("x", server.MaxBookPageRunes+1)}, nil)); err == nil {
		t.Error("EditBook oversized page succeeded")
	}
	longTitle := strings.Repeat("t", server.MaxBookTitleRunes+1)
	if err := validateEditBookPayload(server.EncodeEditBookPacket(0, []string{"ok"}, &longTitle)); err == nil {
		t.Error("EditBook oversized title succeeded")
	}
	if err := validateEditBookPayload(append(server.EncodeEditBookPacket(0, []string{"ok"}, nil), 0x01)); err == nil {
		t.Error("EditBook trailing byte succeeded")
	}

	// SignUpdate: OOB coords, oversized line, trailing byte.
	if err := validateSignUpdatePayload(protocol.NewWriter(64).Position(maxWorldBlockCoordXZ+10, 64, 0).Bool(true).String("").String("").String("").String("").Bytes()); err == nil {
		t.Error("SignUpdate OOB coords succeeded")
	}
	if err := validateSignUpdatePayload(protocol.NewWriter(512).Position(0, 64, 0).Bool(true).String(strings.Repeat("s", server.MaxSignLineRunes+1)).String("").String("").String("").Bytes()); err == nil {
		t.Error("SignUpdate oversized line succeeded")
	}
	if err := validateSignUpdatePayload(protocol.NewWriter(64).Position(0, 64, 0).Bool(true).String("").String("").String("").String("").Byte(1).Bytes()); err == nil {
		t.Error("SignUpdate trailing byte succeeded")
	}

	// RenameItem, SelectTrade, PickItem, PlaceRecipe.
	if _, err := validateRenameItemPayload(make([]byte, maxRenameItemPacketBytes+1)); !errors.Is(err, ErrPlayPayloadTooLarge) {
		t.Errorf("RenameItem oversized = %v, want ErrPlayPayloadTooLarge", err)
	}
	if _, err := validateRenameItemPayload(protocol.NewWriter(16).String("ok").Byte(1).Bytes()); err == nil {
		t.Error("RenameItem trailing byte succeeded")
	}
	if err := validateSelectTradePayload(protocol.NewWriter(8).VarInt(-1).Bytes()); err == nil {
		t.Error("SelectTrade negative index succeeded")
	}
	if err := validateSelectTradePayload(protocol.NewWriter(8).VarInt(maxSelectTradeIndex + 1).Bytes()); err == nil {
		t.Error("SelectTrade excessive index succeeded")
	}
	if err := validatePickItemFromBlockPayload(protocol.NewWriter(16).Position(maxWorldBlockCoordXZ+5, 64, 0).Bool(false).Bytes()); err == nil {
		t.Error("PickItemFromBlock OOB coords succeeded")
	}
	if err := validatePickItemFromEntityPayload(protocol.NewWriter(16).VarInt(0).Bool(false).Bytes()); err == nil {
		t.Error("PickItemFromEntity zero entityID succeeded")
	}
	if _, _, _, err := validatePlaceRecipePayload(protocol.NewWriter(16).VarInt(0).VarInt(-1).Bool(false).Bytes()); err == nil {
		t.Error("PlaceRecipe negative displayID succeeded")
	}

	// Block-entity decoders: OOB coords, oversized strings, NaN integrity, trailing bytes.
	if _, err := DecodeSetCommandBlockPacket(protocol.NewReader(protocol.NewWriter(32).Position(maxWorldBlockCoordXZ+1, 64, 0).String("say hi").VarInt(0).Byte(0).Bytes())); err == nil {
		t.Error("DecodeSetCommandBlockPacket OOB coords succeeded")
	}
	if _, err := DecodeSetCommandMinecartPacket(protocol.NewReader(protocol.NewWriter(32).VarInt(0).String("say hi").Bool(true).Bytes())); err == nil {
		t.Error("DecodeSetCommandMinecartPacket entityID=0 succeeded")
	}
	if _, err := DecodeSetStructureBlockPacket(protocol.NewReader(protocol.NewWriter(64).Position(0, 64, 0).VarInt(0).VarInt(0).String(strings.Repeat("n", maxStructureBlockFieldRunes+1)).
		Byte(0).Byte(0).Byte(0).Byte(1).Byte(1).Byte(1).VarInt(0).VarInt(0).String("").Float32(1).VarLong(0).Byte(0).Bytes())); err == nil {
		t.Error("DecodeSetStructureBlockPacket oversized name succeeded")
	}
	if _, err := DecodeSetStructureBlockPacket(protocol.NewReader(protocol.NewWriter(64).Position(0, 64, 0).VarInt(0).VarInt(0).String("ok").
		Byte(0).Byte(0).Byte(0).Byte(1).Byte(1).Byte(1).VarInt(0).VarInt(0).String("").Float32(float32(math.Inf(1))).VarLong(0).Byte(0).Bytes())); err == nil {
		t.Error("DecodeSetStructureBlockPacket +Inf integrity succeeded")
	}
	if _, err := DecodeSetJigsawBlockPacket(protocol.NewReader(protocol.NewWriter(1024).Position(0, 64, 0).
		String("n").String("t").String("p").String(strings.Repeat("x", maxJigsawFinalStateRunes+1)).String("rollable").VarInt(0).VarInt(0).Bytes())); err == nil {
		t.Error("DecodeSetJigsawBlockPacket oversized finalState succeeded")
	}
	if _, err := DecodeJigsawGeneratePacket(protocol.NewReader(protocol.NewWriter(16).Position(0, 64, 0).VarInt(1).Bool(true).Byte(0x01).Bytes())); err == nil {
		t.Error("DecodeJigsawGeneratePacket trailing byte succeeded")
	}
}

func TestPlayHeavyOpRateLimits(t *testing.T) {
	cServer, cClient := net.Pipe()
	defer cServer.Close()
	defer cClient.Close()
	go func() { _, _ = io.Copy(io.Discard, cClient) }()

	h := &handler{
		conn: NewConn(cServer),
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h.conn.SetState(protocol.StatePlay)

	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		kind  heavyOpKind
		limit int
	}{
		{"command_suggestion", heavyOpCommandSuggestion, heavyOpCommandSuggestionPerSec},
		{"place_recipe", heavyOpPlaceRecipe, heavyOpPlaceRecipePerSec},
		{"edit_book", heavyOpEditBook, heavyOpEditBookPerSec},
		{"sign_update", heavyOpSignUpdate, heavyOpSignUpdatePerSec},
		{"chunk_batch", heavyOpChunkBatch, heavyOpChunkBatchPerSec},
	}
	for _, tc := range cases {
		for i := 0; i < tc.limit; i++ {
			if err := h.checkHeavyOpRateLimit(tc.kind, base); err != nil {
				t.Fatalf("%s call %d/%d failed: %v", tc.name, i+1, tc.limit, err)
			}
		}
		if err := h.checkHeavyOpRateLimit(tc.kind, base); !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("%s call %d = %v, want ErrPacketRateLimitExceeded", tc.name, tc.limit+1, err)
		}
		// Next second resets the bucket cleanly.
		if err := h.checkHeavyOpRateLimit(tc.kind, base.Add(time.Second)); err != nil {
			t.Fatalf("%s call after 1s window reset failed: %v", tc.name, err)
		}
	}

	// Disabled rate limit bypasses heavy-op limits too.
	h.rateLimitMaxPerSec = -1
	for i := 0; i < heavyOpEditBookPerSec*3; i++ {
		if err := h.checkHeavyOpRateLimit(heavyOpEditBook, base); err != nil {
			t.Fatalf("disabled rate limit rejected heavyOpEditBook #%d: %v", i, err)
		}
	}
}

func TestPlayValidatorsConcurrentRace(t *testing.T) {
	stoneID, _ := world.ItemNameToID("minecraft:stone")
	if stoneID <= 0 {
		stoneID = 1
	}
	creativeOK := protocol.NewWriter(16).Uint16(36).VarInt(16).VarInt(stoneID).Bytes()
	clickOK := server.EncodeContainerClickPacket(server.ContainerClick{
		ContainerID: 0, StateID: 1, Slot: 36, Button: 0, Mode: 0,
	})
	bookOK := server.EncodeEditBookPacket(0, []string{"Hello"}, nil)
	signOK := protocol.NewWriter(64).Position(0, 64, 0).Bool(true).String("a").String("b").String("c").String("d").Bytes()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if err := validateCreativeSlotPayload(creativeOK); err != nil {
					t.Errorf("concurrent creative validation failed: %v", err)
				}
				if err := validateContainerClickPayload(clickOK); err != nil {
					t.Errorf("concurrent container_click validation failed: %v", err)
				}
				if err := validateEditBookPayload(bookOK); err != nil {
					t.Errorf("concurrent edit_book validation failed: %v", err)
				}
				if err := validateSignUpdatePayload(signOK); err != nil {
					t.Errorf("concurrent sign_update validation failed: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
