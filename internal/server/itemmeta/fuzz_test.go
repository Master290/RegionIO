package itemmeta_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// FuzzItemMetaDecode exercises every protocol 775 wire and NBT decoder in
// internal/server/itemmeta with adversarial inputs (oversized counts, negative
// lengths, deeply nested NBT, invalid UTF-8, truncated payloads) to verify
// panic-freedom and bounded resource usage.
func FuzzItemMetaDecode(f *testing.F) {
	// Empty and single-byte seeds.
	f.Add([]byte{})
	f.Add([]byte{0x00})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x07}) // max VarInt (2147483647) DoS count
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x0f}) // -1 VarInt

	// Valid encoded payloads as positive seeds.
	f.Add(itemmeta.EncodeAdventurePredicatePayload([]string{"minecraft:stone", "#minecraft:logs"}))
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodeFireworksComponent(w, itemmeta.FireworksComponent{
			FlightDuration: 2,
			Explosions: []itemmeta.FireworkExplosion{
				{Shape: itemmeta.FireworkShapeStar, Colors: []int32{0xFF0000}, FadeColors: []int32{0x00FF00}, HasTrail: true, HasTwinkle: true},
			},
		})
		f.Add(w.Bytes())
	}
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodePotionContentsComponent(w, itemmeta.PotionContentsComponent{
			PotionID:    recipes.PotionSwiftness,
			HasColor:    true,
			CustomColor: 0x33EBFF,
			CustomEffects: []itemmeta.StatusEffectInstance{
				itemmeta.NewStatusEffectInstance(itemmeta.EffectSpeed, 600, 1),
			},
			CustomName: "turbo",
		})
		f.Add(w.Bytes())
	}
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodeBannerPatternsComponent(w, itemmeta.BannerPatternsComponent{
			Layers: []itemmeta.BannerPatternLayer{{Pattern: "minecraft:skull", Color: "red"}},
		})
		f.Add(w.Bytes())
	}
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodeWrittenBookContentComponent(w, itemmeta.WrittenBookContent{
			Title:      itemmeta.FilterableString{Raw: "Guide"},
			Author:     "Alex",
			Generation: 1,
			Pages:      []itemmeta.FilterableComponent{{Raw: itemmeta.TextComponent("Hello")}},
			Resolved:   true,
		})
		f.Add(w.Bytes())
	}
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodeBundleContentsComponent(w, []world.ItemStack{world.NewNamedItemStack("minecraft:stone", 4)})
		f.Add(w.Bytes())
	}
	{
		w := protocol.NewWriter(64)
		itemmeta.EncodeLodestoneTrackerComponent(w, world.NewLodestoneTracker(world.DimensionOverworld, 10, 64, -20, true))
		f.Add(w.Bytes())
	}
	if trimPayload, err := itemmeta.EncodeArmorTrimPayload(itemmeta.ArmorTrim{Pattern: "minecraft:sentry", Material: "minecraft:gold"}); err == nil {
		f.Add(trimPayload)
	}
	f.Add(itemmeta.TextComponent("Hello").MarshalNBT())

	// Adversarial DoS seed: deeply nested anonymous NBT compounds.
	var deep bytes.Buffer
	for i := 0; i < 64; i++ {
		deep.WriteByte(nbt.TagCompound)
		deep.WriteByte(nbt.TagCompound)
		_ = binary.Write(&deep, binary.BigEndian, uint16(1))
		deep.WriteByte('a')
	}
	f.Add(deep.Bytes())

	// Adversarial DoS seed: invalid UTF-8 string with large VarInt length.
	f.Add([]byte{0x08, 0x00, 0x05, 0xff, 0xfe, 0xfd, 0xfc, 0x80})

	// Adversarial DoS seed: adventure predicate with huge holder set / property count.
	f.Add([]byte{0x01, 0x01, 0xff, 0xff, 0xff, 0x07, 0x01, 0xff, 0xff, 0xff, 0x07})

	f.Fuzz(func(t *testing.T, data []byte) {
		// Cap per-input size to avoid quadratic work in stdlib/test harness on huge random blobs.
		if len(data) > 4096 {
			data = data[:4096]
		}

		// Protocol 775 component decoders.
		_, _ = itemmeta.DecodeAdventurePredicatePayload(protocol.NewReader(data))
		_, _ = itemmeta.DecodeBannerPatternsComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeWritableBookContentComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeWrittenBookContentComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeMapIDComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeArmorTrimPayload(data)
		_, _ = itemmeta.ReadChatComponentNBT(protocol.NewReader(data))
		_, _ = itemmeta.DecodeFireworkExplosionComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeFireworksComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodePotionContentsComponent(protocol.NewReader(data))
		_, _, _ = itemmeta.DecodeSlotWithPotionContents(protocol.NewReader(data))
		_, _ = itemmeta.DecodeBundleContentsComponent(protocol.NewReader(data))
		_, _ = itemmeta.DecodeLodestoneTrackerComponent(protocol.NewReader(data))
		_, _, _ = itemmeta.DecodeSlotWithLodestoneTracker(protocol.NewReader(data))
		_, _ = itemmeta.ReadSimpleItemStack(protocol.NewReader(data))

		// Network NBT decoder -> firework/banner/book NBT parsers (with strict 64KiB quota).
		if tag, err := nbt.UnmarshalWithQuota(data, 64*1024); err == nil {
			switch v := tag.(type) {
			case *nbt.Compound:
				_, _ = itemmeta.ReadFireworkExplosionNBT(v)
				_, _ = itemmeta.ReadFireworksNBT(v)
				if raw, ok := v.Get("patterns"); ok {
					if list, ok := raw.(nbt.List); ok {
						_ = itemmeta.BannerPatternsFromNBT(list)
					}
				}
				_ = itemmeta.WritableBookContentFromNBT(v)
				_ = itemmeta.WrittenBookContentFromNBT(v)
			case nbt.List:
				_ = itemmeta.BannerPatternsFromNBT(v)
			}
		}
	})
}

func TestItemMetaFireworkPotionShulkerBundleLodestoneRoundTrips(t *testing.T) {
	// FireworkExplosion & FireworksComponent wire + NBT round-trip.
	fw := itemmeta.FireworksComponent{
		FlightDuration: 3,
		Explosions: []itemmeta.FireworkExplosion{
			{
				Shape:      itemmeta.FireworkShapeCreeper,
				Colors:     []int32{0xB3312C, 0xDECF2A},
				FadeColors: []int32{0x41CD34},
				HasTrail:   true,
				HasTwinkle: true,
			},
		},
	}
	w := protocol.NewWriter(64)
	itemmeta.EncodeFireworksComponent(w, fw)
	gotFW, err := itemmeta.DecodeFireworksComponent(protocol.NewReader(w.Bytes()))
	if err != nil {
		t.Fatalf("DecodeFireworksComponent: %v", err)
	}
	if gotFW.FlightDuration != 3 || len(gotFW.Explosions) != 1 || gotFW.Explosions[0].Shape != itemmeta.FireworkShapeCreeper || !gotFW.Explosions[0].HasTrail || !gotFW.Explosions[0].HasTwinkle {
		t.Fatalf("fireworks wire round-trip mismatch: %+v", gotFW)
	}
	fwNBT := itemmeta.WriteFireworksNBT(fw)
	gotFWNBT, ok := itemmeta.ReadFireworksNBT(fwNBT)
	if !ok || gotFWNBT.FlightDuration != 3 || len(gotFWNBT.Explosions) != 1 || gotFWNBT.Explosions[0].Shape != itemmeta.FireworkShapeCreeper {
		t.Fatalf("fireworks NBT round-trip mismatch: ok=%v got=%+v", ok, gotFWNBT)
	}
	if rgb, ok := itemmeta.FireworkColorFromDyeItem("minecraft:red_dye"); !ok || rgb != 0xB3312C {
		t.Fatalf("FireworkColorFromDyeItem mismatch: ok=%v rgb=%#x", ok, rgb)
	}

	// PotionContentsComponent wire round-trip + registry checks.
	if !itemmeta.PotionHasInstantEffect(recipes.PotionHealing) {
		t.Fatalf("expected healing potion to have instant effect")
	}
	if itemmeta.PotionColor(recipes.PotionWater) != itemmeta.DefaultPotionWaterColorRGB {
		t.Fatalf("water color mismatch: got %#x", itemmeta.PotionColor(recipes.PotionWater))
	}
	pc := itemmeta.PotionContentsComponent{
		PotionID:    recipes.PotionStrongSwiftness,
		HasColor:    true,
		CustomColor: 0x112233,
		CustomEffects: []itemmeta.StatusEffectInstance{
			itemmeta.NewStatusEffectInstance(itemmeta.EffectRegeneration, 200, 1),
		},
		CustomName: "elixir",
	}
	pw := protocol.NewWriter(64)
	itemmeta.EncodePotionContentsComponent(pw, pc)
	gotPC, err := itemmeta.DecodePotionContentsComponent(protocol.NewReader(pw.Bytes()))
	if err != nil {
		t.Fatalf("DecodePotionContentsComponent: %v", err)
	}
	if gotPC.PotionID != recipes.PotionStrongSwiftness || !gotPC.HasColor || gotPC.CustomColor != 0x112233 || len(gotPC.CustomEffects) != 1 || gotPC.CustomName != "elixir" {
		t.Fatalf("potion wire round-trip mismatch: %+v", gotPC)
	}
	// Slot with potion contents round-trip.
	spw := protocol.NewWriter(64)
	itemmeta.EncodeSlotWithPotionContents(spw, world.NewNamedItemStack("minecraft:potion", 1), recipes.PotionSwiftness)
	gotSt, gotSlotPC, err := itemmeta.DecodeSlotWithPotionContents(protocol.NewReader(spw.Bytes()))
	if err != nil || gotSt.Count != 1 || gotSlotPC.PotionID != recipes.PotionSwiftness {
		t.Fatalf("DecodeSlotWithPotionContents mismatch: st=%+v pc=%+v err=%v", gotSt, gotSlotPC, err)
	}

	// ShulkerBoxItemData clone & helpers.
	sh := &itemmeta.ShulkerBoxItemData{CustomName: "LootBox"}
	sh.Slots[0] = world.NewNamedItemStack("minecraft:diamond", 12)
	sh.SlotMeta[0] = itemmeta.ItemMeta{Damage: 5, CustomName: "Gem"}
	shCopy := sh.Clone()
	shCopy.Slots[0].Count = 1
	if sh.Slots[0].Count != 12 || !sh.HasAnyItems() || sh.IsEmpty() {
		t.Fatalf("ShulkerBoxItemData clone/empty invariant failed")
	}
	if !itemmeta.IsShulkerBoxItemOrBlock("minecraft:red_shulker_box") {
		t.Fatalf("expected red_shulker_box to be shulker box")
	}

	// Bundle weight, insertion, wire round-trip.
	if !itemmeta.IsBundleItem("minecraft:cyan_bundle") || itemmeta.CanInsertIntoBundle("minecraft:shulker_box") {
		t.Fatalf("bundle predicate mismatch")
	}
	items, ins := itemmeta.InsertStackIntoBundleList(nil, world.NewNamedItemStack("minecraft:ender_pearl", 20), nil)
	if ins != 16 || itemmeta.BundleTotalWeight(items) != 64 {
		t.Fatalf("bundle insert weight mismatch: ins=%d weight=%d", ins, itemmeta.BundleTotalWeight(items))
	}
	bw := protocol.NewWriter(64)
	itemmeta.EncodeBundleContentsComponent(bw, items)
	gotBundle, err := itemmeta.DecodeBundleContentsComponent(protocol.NewReader(bw.Bytes()))
	if err != nil || len(gotBundle) != 1 || gotBundle[0].Count != 16 {
		t.Fatalf("DecodeBundleContentsComponent mismatch: got=%+v err=%v", gotBundle, err)
	}

	// LodestoneTracker slot wire round-trip.
	lt := world.NewLodestoneTracker(world.DimensionNether, 12, 70, -34, true)
	lw := protocol.NewWriter(64)
	itemmeta.EncodeSlotWithLodestoneTracker(lw, world.NewNamedItemStack(itemmeta.CompassItemID, 1), &lt)
	gotComp, gotLT, err := itemmeta.DecodeSlotWithLodestoneTracker(protocol.NewReader(lw.Bytes()))
	if err != nil || gotComp.Count != 1 || gotLT == nil || *gotLT != lt {
		t.Fatalf("DecodeSlotWithLodestoneTracker mismatch: st=%+v lt=%+v err=%v", gotComp, gotLT, err)
	}
}
