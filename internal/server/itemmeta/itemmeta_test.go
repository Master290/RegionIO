package itemmeta_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/registry"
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

func TestItemMetaCloneEnchantmentsAndAdventurePredicates(t *testing.T) {
	m := itemmeta.ItemMeta{
		Damage:     12,
		CustomName: "Excalibur",
		RepairCost: 3,
		CanPlaceOn: []string{"Stone", "#minecraft:logs", "  #planks "},
		CanBreak:   []string{"obsidian", "#mineable/pickaxe"},
		BucketAxolotl: &itemmeta.AxolotlBucketData2612{
			Variant:    4,
			AgeTicks:   -12000,
			Health:     14.0,
			CustomName: "Blue",
		},
	}
	m.SetEnchantment("sharpness", 5)
	m.SetEnchantment("minecraft:unbreaking", 3)
	m.SetStoredEnchantment("mending", 1)

	if m.IsEmpty() || !m.HasEnchantments() {
		t.Fatal("expected non-empty ItemMeta with enchantments")
	}
	if m.EnchantmentLevel("SHARPNESS") != 5 || m.StoredEnchantmentLevel("minecraft:mending") != 1 {
		t.Fatalf("unexpected enchantment levels: sharp=%d mend=%d", m.EnchantmentLevel("SHARPNESS"), m.StoredEnchantmentLevel("minecraft:mending"))
	}

	sorted := m.SortedEnchantments()
	wantSorted := []itemmeta.EnchantmentInstance{
		{ID: "minecraft:sharpness", Level: 5},
		{ID: "minecraft:unbreaking", Level: 3},
	}
	if !reflect.DeepEqual(sorted, wantSorted) {
		t.Fatalf("SortedEnchantments=%+v, want %+v", sorted, wantSorted)
	}

	// Deep copy isolation.
	cp := m.Clone()
	cp.SetEnchantment("sharpness", 0)
	cp.BucketAxolotl.CustomName = "Changed"
	if m.EnchantmentLevel("sharpness") != 5 {
		t.Fatal("Clone shared Enchantments map")
	}
	if m.BucketAxolotl.CustomName != "Blue" {
		t.Fatal("Clone shared BucketAxolotl pointer")
	}

	// Adventure predicate normalization & protocol 775 wire round-trip.
	norm := itemmeta.NormalizeAdventureBlockEntries([]string{"Stone", " #logs ", "", "#"})
	if !reflect.DeepEqual(norm, []string{"minecraft:stone", "#minecraft:logs"}) {
		t.Fatalf("NormalizeAdventureBlockEntries=%v", norm)
	}
	encoded := itemmeta.EncodeAdventurePredicatePayload(norm)
	decoded, err := itemmeta.DecodeAdventurePredicatePayload(protocol.NewReader(encoded))
	if err != nil {
		t.Fatalf("DecodeAdventurePredicatePayload: %v", err)
	}
	if !reflect.DeepEqual(decoded, norm) {
		t.Fatalf("AdventurePredicate round-trip=%v, want %v", decoded, norm)
	}
}

func TestArmorTrimSlotRoundTrip(t *testing.T) {
	if len(itemmeta.AllTrimPatterns()) != 18 || len(itemmeta.AllTrimMaterials()) != 11 {
		t.Fatalf("unexpected trim table sizes: patterns=%d materials=%d", len(itemmeta.AllTrimPatterns()), len(itemmeta.AllTrimMaterials()))
	}
	trim := itemmeta.ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:silence"}
	if !trim.IsValid() {
		t.Fatal("expected valid gold/silence trim")
	}

	meta := itemmeta.ItemMeta{
		Damage:     7,
		CustomName: "Royal Chestplate",
		RepairCost: 2,
		CanBreak:   []string{"minecraft:stone"},
	}
	meta.SetEnchantment("minecraft:protection", 4)
	meta.SetEnchantment("minecraft:unbreaking", 3)

	stack := world.NewNamedItemStack("minecraft:diamond_chestplate", 1)
	enchIdx := map[string]int32{
		"minecraft:protection": 10,
		"minecraft:unbreaking": 20,
	}
	enchByIdx := map[int32]string{
		10: "minecraft:protection",
		20: "minecraft:unbreaking",
	}

	w := protocol.NewWriter(64)
	itemmeta.WriteSlotWithArmorTrim(w, stack, meta, trim, func(id string) (int32, bool) {
		idx, ok := enchIdx[id]
		return idx, ok
	})
	gotStack, gotMeta, gotTrim, err := itemmeta.ReadSlotWithArmorTrim(protocol.NewReader(w.Bytes()), func(idx int32) (string, bool) {
		id, ok := enchByIdx[idx]
		return id, ok
	})
	if err != nil {
		t.Fatalf("ReadSlotWithArmorTrim: %v", err)
	}
	if gotStack.ResolvedID() != "minecraft:diamond_chestplate" || gotStack.Count != 1 {
		t.Fatalf("stack mismatch: %+v", gotStack)
	}
	if gotMeta.Damage != 7 || gotMeta.CustomName != "Royal Chestplate" || gotMeta.RepairCost != 2 ||
		gotMeta.EnchantmentLevel("minecraft:protection") != 4 || gotMeta.EnchantmentLevel("minecraft:unbreaking") != 3 ||
		!reflect.DeepEqual(gotMeta.CanBreak, []string{"minecraft:stone"}) {
		t.Fatalf("meta mismatch: %+v", gotMeta)
	}
	if !gotTrim.Equal(trim) {
		t.Fatalf("trim mismatch: got=%+v want=%+v", gotTrim, trim)
	}
}

func TestBannerPatternsComponentRoundTrip(t *testing.T) {
	if ord, ok := itemmeta.BannerDyeColorOrdinal("red"); !ok || ord != 14 {
		t.Fatalf("BannerDyeColorOrdinal(red)=(%d,%v)", ord, ok)
	}
	if name, ok := itemmeta.BannerDyeColorFromOrdinal(15); !ok || name != "black" {
		t.Fatalf("BannerDyeColorFromOrdinal(15)=(%q,%v)", name, ok)
	}
	if pat, ok := itemmeta.IsBannerPatternItem("creeper_banner_pattern"); !ok || pat != "minecraft:creeper" {
		t.Fatalf("IsBannerPatternItem=(%q,%v)", pat, ok)
	}
	if col, ok := itemmeta.BannerColorFromItem("minecraft:cyan_banner"); !ok || col != "cyan" {
		t.Fatalf("BannerColorFromItem=(%q,%v)", col, ok)
	}

	comp := itemmeta.BannerPatternsComponent{}.
		WithAddedLayer("creeper", "red").
		WithAddedLayer("minecraft:border", "black")
	if len(comp.Layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(comp.Layers))
	}

	// NBT round-trip.
	decNBT := itemmeta.BannerPatternsFromNBT(comp.ToNBT())
	if !reflect.DeepEqual(decNBT, comp) {
		t.Fatalf("BannerPatterns NBT mismatch: got=%+v want=%+v", decNBT, comp)
	}

	// Protocol 775 stream codec round-trip.
	w := protocol.NewWriter(32)
	itemmeta.EncodeBannerPatternsComponent(w, comp)
	decWire, err := itemmeta.DecodeBannerPatternsComponent(protocol.NewReader(w.Bytes()))
	if err != nil {
		t.Fatalf("DecodeBannerPatternsComponent: %v", err)
	}
	if !reflect.DeepEqual(decWire, comp) {
		t.Fatalf("BannerPatterns wire mismatch: got=%+v want=%+v", decWire, comp)
	}

	// Wash top layer.
	washed, ok := comp.WithoutTopLayer()
	if !ok || len(washed.Layers) != 1 || washed.Layers[0].Pattern != "minecraft:creeper" {
		t.Fatalf("WithoutTopLayer=(%+v,%v)", washed, ok)
	}
}

func TestBookContentValidationNBTAndWireRoundTrip(t *testing.T) {
	// Sanitization rules.
	cleanPage, err := itemmeta.SanitizeBookPage("Hello §4World\x00\nLine2\tTab")
	if err != nil || cleanPage != "Hello 4World\nLine2\tTab" {
		t.Fatalf("SanitizeBookPage=(%q,%v)", cleanPage, err)
	}
	if _, err := itemmeta.SanitizeBookPage(strings.Repeat("a", itemmeta.MaxBookPageRunes+1)); err == nil {
		t.Fatal("expected error for oversized page")
	}
	cleanTitle, err := itemmeta.SanitizeBookTitle("  My §lBook\nTitle  ")
	if err != nil || cleanTitle != "My lBookTitle" {
		t.Fatalf("SanitizeBookTitle=(%q,%v)", cleanTitle, err)
	}
	if _, err := itemmeta.SanitizeBookTitle("   \x00\n  "); err == nil {
		t.Fatal("expected error for empty sanitized title")
	}

	// WritableBookContent NBT + wire round-trip.
	writable := itemmeta.WritableBookContent{
		Pages: []itemmeta.FilterableString{
			{Raw: "Page 1"},
			{Raw: "Page 2", Filtered: "Page ***", HasFiltered: true},
		},
	}
	if writable.Pages[1].Effective() != "Page ***" {
		t.Fatalf("Effective=%q", writable.Pages[1].Effective())
	}
	if got := itemmeta.WritableBookContentFromNBT(writable.ToNBT()); !reflect.DeepEqual(got, writable) {
		t.Fatalf("WritableBook NBT mismatch: got=%+v want=%+v", got, writable)
	}
	w1 := protocol.NewWriter(64)
	itemmeta.EncodeWritableBookContentComponent(w1, writable)
	if got, err := itemmeta.DecodeWritableBookContentComponent(protocol.NewReader(w1.Bytes())); err != nil || !reflect.DeepEqual(got, writable) {
		t.Fatalf("WritableBook wire mismatch: got=%+v err=%v", got, err)
	}

	// WrittenBookContent NBT + wire round-trip.
	boldTrue := true
	written := itemmeta.WrittenBookContent{
		Title:      itemmeta.FilterableString{Raw: "Chronicles"},
		Author:     "CoreArch",
		Generation: itemmeta.BookGenerationCopyOfOriginal,
		Pages: []itemmeta.FilterableComponent{
			{Raw: itemmeta.ChatComponent{Text: "Chapter 1", Color: "gold", Bold: &boldTrue}},
			{Raw: itemmeta.TextComponent("Plain page")},
		},
		Resolved: true,
	}
	if !written.CanBeCopied() {
		t.Fatal("expected copy-of-original book to be copyable")
	}
	copyOfCopy := written.Clone()
	copyOfCopy.Generation = itemmeta.BookGenerationCopyOfCopy
	if copyOfCopy.CanBeCopied() {
		t.Fatal("copy-of-copy book must NOT be copyable")
	}

	decWrittenNBT := itemmeta.WrittenBookContentFromNBT(written.ToNBT())
	if decWrittenNBT.Title != written.Title || decWrittenNBT.Author != written.Author ||
		decWrittenNBT.Generation != written.Generation || !decWrittenNBT.Resolved ||
		!reflect.DeepEqual(decWrittenNBT.PlainPages(), []string{"Chapter 1", "Plain page"}) {
		t.Fatalf("WrittenBook NBT mismatch: %+v", decWrittenNBT)
	}

	w2 := protocol.NewWriter(128)
	itemmeta.EncodeWrittenBookContentComponent(w2, written)
	decWrittenWire, err := itemmeta.DecodeWrittenBookContentComponent(protocol.NewReader(w2.Bytes()))
	if err != nil {
		t.Fatalf("DecodeWrittenBookContentComponent: %v", err)
	}
	if decWrittenWire.Title != written.Title || decWrittenWire.Author != written.Author ||
		decWrittenWire.Generation != written.Generation || !decWrittenWire.Resolved ||
		!reflect.DeepEqual(decWrittenWire.PlainPages(), []string{"Chapter 1", "Plain page"}) {
		t.Fatalf("WrittenBook wire mismatch: %+v", decWrittenWire)
	}
}

func TestChatComponentAndMapIDRoundTrips(t *testing.T) {
	// ChatComponent JSON + NBT + wire round-trip.
	comp, err := itemmeta.ParseChatComponentJSON(`[{"text":"Hello ","color":"#ffaa00","bold":true},{"translate":"multiplayer.player.joined","with":[{"text":"Alex"}]}]`)
	if err != nil {
		t.Fatalf("ParseChatComponentJSON: %v", err)
	}
	if got := comp.PlainText(); got != "Hello Alex joined the game" {
		t.Fatalf("PlainText=%q", got)
	}
	decWire, err := itemmeta.ReadChatComponentNBT(protocol.NewReader(comp.MarshalNBT()))
	if err != nil || decWire.PlainText() != comp.PlainText() || decWire.Color != "#FFAA00" {
		t.Fatalf("ChatComponent wire mismatch: got=%+v err=%v", decWire, err)
	}
	nbtList := itemmeta.EncodeChatComponentsNBTList([]itemmeta.ChatComponent{
		itemmeta.TextComponent("plain"),
		itemmeta.ColoredTextComponent("styled", "aqua"),
	})
	if nbtList.ElemID != nbt.TagCompound || len(nbtList.Elems) != 2 {
		t.Fatalf("EncodeChatComponentsNBTList mismatch: %+v", nbtList)
	}
	if itemmeta.DecodeChatComponentTagCompat(nbtList.Elems[0]).PlainText() != "plain" ||
		itemmeta.DecodeChatComponentTagCompat(nbtList.Elems[1]).Color != "aqua" {
		t.Fatal("DecodeChatComponentTagCompat mismatch")
	}

	// MapID NBT + wire + slot round-trip.
	id := itemmeta.MapID(42)
	if !id.Valid() || itemmeta.MapID(-1).Valid() {
		t.Fatal("MapID.Valid mismatch")
	}
	nbtComp := nbt.NewCompound().Set("minecraft:map_id", id.ToNBT())
	if gotID, ok := itemmeta.MapIDFromNBT(nbtComp); !ok || gotID != id {
		t.Fatalf("MapIDFromNBT=(%d,%v)", gotID, ok)
	}
	mw := protocol.NewWriter(8)
	itemmeta.EncodeMapIDComponent(mw, id)
	if gotID, err := itemmeta.DecodeMapIDComponent(protocol.NewReader(mw.Bytes())); err != nil || gotID != id {
		t.Fatalf("MapID wire mismatch: got=%d err=%v", gotID, err)
	}

	sw := protocol.NewWriter(32)
	itemmeta.EncodeSlotWithMapIDAndPostProcessing(sw, world.NewNamedItemStack(itemmeta.FilledMapItemID, 1), 42, true, itemmeta.MapPostProcessingScale, true)
	sr := protocol.NewReader(sw.Bytes())
	cnt, _ := sr.VarInt()
	_, _ = sr.VarInt() // itemID
	added, _ := sr.VarInt()
	removed, _ := sr.VarInt()
	c1, _ := sr.VarInt()
	v1, _ := sr.VarInt()
	c2, _ := sr.VarInt()
	v2, _ := sr.VarInt()
	if cnt != 1 || added != 2 || removed != 0 || c1 != itemmeta.DataComponentMapID || v1 != 42 || c2 != itemmeta.DataComponentMapPostProcessing || v2 != itemmeta.MapPostProcessingScale {
		t.Fatalf("MapID slot encoding mismatch: cnt=%d added=%d c1=%d v1=%d c2=%d v2=%d", cnt, added, c1, v1, c2, v2)
	}
}

func TestItemMetaConcurrentRace(t *testing.T) {
	// Exercise concurrent cloning, codec calls, and registry lookups under -race.
	_ = registry.Index("minecraft:banner_pattern", "minecraft:creeper")
	baseMeta := itemmeta.ItemMeta{
		Damage:     5,
		CustomName: "RaceBlade",
		CanBreak:   []string{"minecraft:stone"},
		BucketAxolotl: &itemmeta.AxolotlBucketData2612{
			Variant: 2,
			Health:  14,
		},
	}
	baseMeta.SetEnchantment("minecraft:sharpness", 5)
	baseBanner := itemmeta.BannerPatternsComponent{}.WithAddedLayer("creeper", "red")
	baseBook := itemmeta.WrittenBookContent{
		Title:  itemmeta.FilterableString{Raw: "RaceBook"},
		Author: "Tester",
		Pages:  []itemmeta.FilterableComponent{{Raw: itemmeta.TextComponent("Page 1")}},
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				m := baseMeta.Clone()
				m.SetEnchantment("minecraft:unbreaking", (id%3)+1)
				_ = m.SortedEnchantments()

				bw := protocol.NewWriter(32)
				itemmeta.EncodeBannerPatternsComponent(bw, baseBanner)
				if _, err := itemmeta.DecodeBannerPatternsComponent(protocol.NewReader(bw.Bytes())); err != nil {
					t.Errorf("banner decode err: %v", err)
					return
				}

				kw := protocol.NewWriter(64)
				itemmeta.EncodeWrittenBookContentComponent(kw, baseBook)
				if _, err := itemmeta.DecodeWrittenBookContentComponent(protocol.NewReader(kw.Bytes())); err != nil {
					t.Errorf("book decode err: %v", err)
					return
				}

				if _, err := itemmeta.EncodeArmorTrimPayload(itemmeta.ArmorTrim{Material: "minecraft:diamond", Pattern: "minecraft:dune"}); err != nil {
					t.Errorf("trim encode err: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
