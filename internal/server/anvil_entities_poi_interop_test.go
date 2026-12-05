package server

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

func writeRawVanillaEntityChunk(t *testing.T, entitiesDir string, cx, cz int32, entities []*nbt.Compound) {
	t.Helper()
	rx := int(cx >> 5)
	rz := int(cz >> 5)
	lx := int(cx) - rx*32
	lz := int(cz) - rz*32

	rf, err := world.OpenRegion(entitiesDir, rx, rz)
	if err != nil {
		t.Fatalf("OpenRegion(%s, %d, %d): %v", entitiesDir, rx, rz, err)
	}
	defer rf.Close()

	elems := make([]nbt.Tag, 0, len(entities))
	for _, e := range entities {
		elems = append(elems, e)
	}
	elemID := byte(nbt.TagEnd)
	if len(elems) > 0 {
		elemID = nbt.TagCompound
	}
	root := nbt.NewCompound().
		Set("DataVersion", nbt.Int(world.CurrentDataVersion)).
		Set("Position", nbt.IntArray{cx, cz}).
		Set("Entities", nbt.List{ElemID: elemID, Elems: elems})
	if err := rf.WriteChunk(lx, lz, nbt.MarshalNamed("", root)); err != nil {
		t.Fatalf("WriteChunk(%d,%d): %v", cx, cz, err)
	}
}

func readRawVanillaRegionCompound(t *testing.T, dir string, cx, cz int32) *nbt.Compound {
	t.Helper()
	rx := int(cx >> 5)
	rz := int(cz >> 5)
	lx := int(cx) - rx*32
	lz := int(cz) - rz*32

	rf, err := world.OpenRegion(dir, rx, rz)
	if err != nil {
		t.Fatalf("OpenRegion(%s, %d, %d): %v", dir, rx, rz, err)
	}
	defer rf.Close()

	raw, err := rf.ReadChunk(lx, lz)
	if err != nil {
		t.Fatalf("ReadChunk(%s, %d,%d): %v", dir, cx, cz, err)
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed(%s, %d,%d): %v", dir, cx, cz, err)
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		t.Fatalf("root compound invalid in %s (%d,%d)", dir, cx, cz)
	}
	return root
}

func TestAnvilRawVanilla2612EntitiesInteropRoundTrip(t *testing.T) {
	worldDir := t.TempDir()

	ownerUUID := OfflineUUID("VanillaOwner")
	wolfUUID := OfflineUUID("VanillaWolf")
	sheepUUID := OfflineUUID("VanillaSheep")
	villagerUUID := OfflineUUID("VanillaVillager")
	cartUUID := OfflineUUID("VanillaCart")
	frameUUID := OfflineUUID("VanillaFrame")
	creeperUUID := OfflineUUID("VanillaCreeper")
	slimeUUID := OfflineUUID("VanillaSlime")
	zombieUUID := OfflineUUID("VanillaZombie")
	magmaUUID := OfflineUUID("VanillaMagma")
	shulkerUUID := OfflineUUID("VanillaShulker")

	// 1. Write a pure Vanilla 26.1.2 Overworld entities/r.0.0.mca (NO RegionIO .dat files!).
	owEntities := []*nbt.Compound{
		// Tamed Wolf with JSON CustomName, Owner, Sitting, CollarColor, variant, 26.1.2 equipment.body.
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:wolf")).
			Set("UUID", uuidToIntArrayNBT(wolfUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(4.5), nbt.Double(65.0), nbt.Double(6.5)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(90.0), nbt.Float(-5.0)}}).
			Set("OnGround", nbt.Byte(1)).
			Set("Health", nbt.Float(32.5)).
			Set("CustomName", nbt.String(`{"text":"Shadow"}`)).
			Set("CustomNameVisible", nbt.Byte(1)).
			Set("PersistenceRequired", nbt.Byte(1)).
			Set("Owner", uuidToIntArrayNBT(ownerUUID)).
			Set("Sitting", nbt.Byte(1)).
			Set("CollarColor", nbt.Byte(11)).
			Set("variant", nbt.String("minecraft:snowy")).
			Set("equipment", nbt.NewCompound().Set("body", nbt.NewCompound().
				Set("id", nbt.String("minecraft:wolf_armor")).
				Set("count", nbt.Int(1)),
			)),

		// Baby sheared red sheep (Age: -24000).
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:sheep")).
			Set("UUID", uuidToIntArrayNBT(sheepUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(6.5), nbt.Double(65.0), nbt.Double(6.5)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("OnGround", nbt.Byte(1)).
			Set("Health", nbt.Float(8.0)).
			Set("Age", nbt.Int(-24000)).
			Set("Color", nbt.Byte(14)).
			Set("Sheared", nbt.Byte(1)),

		// Villager with VillagerData, Xp, and Offers.Recipes.
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:villager")).
			Set("UUID", uuidToIntArrayNBT(villagerUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(8.5), nbt.Double(65.0), nbt.Double(6.5)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(180.0), nbt.Float(0)}}).
			Set("OnGround", nbt.Byte(1)).
			Set("Health", nbt.Float(20.0)).
			Set("VillagerData", nbt.NewCompound().
				Set("profession", nbt.String("minecraft:librarian")).
				Set("type", nbt.String("minecraft:snow")).
				Set("level", nbt.Int(3))).
			Set("Xp", nbt.Int(120)).
			Set("Offers", nbt.NewCompound().Set("Recipes", nbt.List{
				ElemID: nbt.TagCompound,
				Elems: []nbt.Tag{
					nbt.NewCompound().
						Set("buy", nbt.NewCompound().Set("id", nbt.String("minecraft:emerald")).Set("count", nbt.Int(10))).
						Set("sell", nbt.NewCompound().Set("id", nbt.String("minecraft:book")).Set("count", nbt.Int(1))).
						Set("uses", nbt.Int(2)).
						Set("maxUses", nbt.Int(12)).
						Set("xp", nbt.Int(5)),
				},
			})),

		// Chest Minecart with inventory items.
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:chest_minecart")).
			Set("UUID", uuidToIntArrayNBT(cartUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(10.5), nbt.Double(65.0), nbt.Double(6.5)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("OnGround", nbt.Byte(1)).
			Set("CustomName", nbt.String("LootCart")).
			Set("Items", nbt.List{
				ElemID: nbt.TagCompound,
				Elems: []nbt.Tag{
					nbt.NewCompound().
						Set("Slot", nbt.Byte(0)).
						Set("id", nbt.String("minecraft:diamond")).
						Set("count", nbt.Int(5)),
				},
			}),

		// Item Frame with Item, ItemRotation, Fixed.
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:item_frame")).
			Set("UUID", uuidToIntArrayNBT(frameUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(12.5), nbt.Double(65.5), nbt.Double(6.5)}}).
			Set("Motion", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(0), nbt.Double(0), nbt.Double(0)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("TileX", nbt.Int(12)).
			Set("TileY", nbt.Int(65)).
			Set("TileZ", nbt.Int(6)).
			Set("block_pos", nbt.IntArray{12, 65, 6}).
			Set("Facing", nbt.Byte(3)).
			Set("ItemRotation", nbt.Byte(2)).
			Set("Fixed", nbt.Byte(1)).
			Set("Item", nbt.NewCompound().
				Set("id", nbt.String("minecraft:nether_star")).
				Set("count", nbt.Int(1))),

		// Charged Creeper (`powered: 1b`).
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:creeper")).
			Set("UUID", uuidToIntArrayNBT(creeperUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(3.5), nbt.Double(65.0), nbt.Double(10.5)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("Health", nbt.Float(20.0)).
			Set("powered", nbt.Byte(1)),

		// Slime (`Size: 3` -> Vanilla 0-based => RegionIO size 4).
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:slime")).
			Set("UUID", uuidToIntArrayNBT(slimeUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(5.5), nbt.Double(65.0), nbt.Double(10.5)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("Health", nbt.Float(16.0)).
			Set("Size", nbt.Int(3)),

		// Zombie with classic Vanilla HandItems + ArmorItems (must load cleanly and re-save as 26.1.2 `equipment`).
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:zombie")).
			Set("UUID", uuidToIntArrayNBT(zombieUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(7.5), nbt.Double(65.0), nbt.Double(10.5)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("Health", nbt.Float(20.0)).
			Set("PersistenceRequired", nbt.Byte(1)).
			Set("HandItems", nbt.List{
				ElemID: nbt.TagCompound,
				Elems: []nbt.Tag{
					nbt.NewCompound().Set("id", nbt.String("minecraft:iron_sword")).Set("count", nbt.Int(1)),
					nbt.NewCompound(),
				},
			}).
			Set("ArmorItems", nbt.List{
				ElemID: nbt.TagCompound,
				Elems: []nbt.Tag{
					nbt.NewCompound(),
					nbt.NewCompound(),
					nbt.NewCompound().Set("id", nbt.String("minecraft:golden_chestplate")).Set("count", nbt.Int(1)),
					nbt.NewCompound().Set("id", nbt.String("minecraft:iron_helmet")).Set("count", nbt.Int(1)),
				},
			}),
	}
	writeRawVanillaEntityChunk(t, filepath.Join(worldDir, "entities"), 0, 0, owEntities)

	// Nether DIM-1/entities/r.0.0.mca -> Magma Cube (`Size: 2` => size 3).
	writeRawVanillaEntityChunk(t, filepath.Join(worldDir, "DIM-1", "entities"), 0, 0, []*nbt.Compound{
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:magma_cube")).
			Set("UUID", uuidToIntArrayNBT(magmaUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(4.5), nbt.Double(70.0), nbt.Double(4.5)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("Health", nbt.Float(9.0)).
			Set("Size", nbt.Int(2)),
	})

	// End DIM1/entities/r.0.0.mca -> Shulker (`Color: 10b`, `AttachFace: 0b`, `Peek: 30b`).
	writeRawVanillaEntityChunk(t, filepath.Join(worldDir, "DIM1", "entities"), 0, 0, []*nbt.Compound{
		nbt.NewCompound().
			Set("id", nbt.String("minecraft:shulker")).
			Set("UUID", uuidToIntArrayNBT(shulkerUUID)).
			Set("Pos", nbt.List{ElemID: nbt.TagDouble, Elems: []nbt.Tag{nbt.Double(8.5), nbt.Double(65.0), nbt.Double(8.5)}}).
			Set("Rotation", nbt.List{ElemID: nbt.TagFloat, Elems: []nbt.Tag{nbt.Float(0), nbt.Float(0)}}).
			Set("Health", nbt.Float(30.0)).
			Set("Color", nbt.Byte(10)).
			Set("AttachFace", nbt.Byte(0)).
			Set("Peek", nbt.Byte(30)),
	})

	// 2. Boot RegionIO server #1 directly on the raw Vanilla world directory!
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	byUUID := make(map[[16]byte]world.Entity)
	for _, e := range srv1.Entities().AppendAll(nil) {
		byUUID[e.UUID] = e
	}

	// Verify Wolf.
	wolf, ok := byUUID[wolfUUID]
	if !ok {
		t.Fatalf("raw Vanilla wolf failed to load from entities/r.0.0.mca")
	}
	if srv1.GetMobCustomName2612(wolf.ID) != "Shadow" || !srv1.GetMobCustomNameVisible2612(wolf.ID) || !srv1.IsMobPersistenceRequired2612(wolf.ID) {
		t.Fatalf("wolf meta mismatch: name=%q vis=%v persist=%v",
			srv1.GetMobCustomName2612(wolf.ID), srv1.GetMobCustomNameVisible2612(wolf.ID), srv1.IsMobPersistenceRequired2612(wolf.ID))
	}
	if math.Abs(float64(srv1.MobHealth(wolf.ID)-32.5)) > 0.01 {
		t.Fatalf("wolf health = %v, want 32.5", srv1.MobHealth(wolf.ID))
	}
	if tst, ok := srv1.GetTamedMobState(wolf.ID); !ok || !tst.Tamed || !tst.Sitting || tst.OwnerUUID != ownerUUID || tst.CollarColor != 11 {
		t.Fatalf("wolf tamed state mismatch: ok=%v state=%+v", ok, tst)
	}
	if srv1.WolfVariant(wolf.ID) != "minecraft:snowy" || srv1.WolfArmor(wolf.ID).ResolvedID() != "minecraft:wolf_armor" {
		t.Fatalf("wolf variant=%q armor=%q", srv1.WolfVariant(wolf.ID), srv1.WolfArmor(wolf.ID).ResolvedID())
	}

	// Verify Sheep.
	sheep, ok := byUUID[sheepUUID]
	if !ok || srv1.SheepColor(sheep.ID) != 14 || !srv1.IsSheepSheared(sheep.ID) || !srv1.IsMobBaby(sheep.ID) {
		t.Fatalf("sheep mismatch: ok=%v color=%d sheared=%v baby=%v", ok, srv1.SheepColor(sheep.ID), srv1.IsSheepSheared(sheep.ID), srv1.IsMobBaby(sheep.ID))
	}

	// Verify Villager.
	vil, ok := byUUID[villagerUUID]
	if !ok {
		t.Fatalf("raw Vanilla villager failed to load")
	}
	vs, ok := srv1.VillagerState(vil.ID)
	if !ok || canonicalResourceName(vs.Profession) != VillagerProfessionLibrarian ||
		canonicalResourceName(vs.VillagerType) != VillagerTypeSnow || vs.Level != 3 || vs.XP != 120 || len(vs.Offers) != 1 {
		t.Fatalf("villager state mismatch: ok=%v state=%+v", ok, vs)
	}

	// Verify Chest Minecart.
	cart, ok := byUUID[cartUUID]
	if !ok {
		t.Fatalf("raw Vanilla chest_minecart failed to load")
	}
	if got := srv1.VehicleContainerSlot(cart.ID, 0); got.ResolvedID() != "minecraft:diamond" || got.Count != 5 {
		t.Fatalf("chest_minecart slot 0 = %+v, want 5x diamond", got)
	}

	// Verify Item Frame.
	frame, ok := byUUID[frameUUID]
	if !ok {
		t.Fatalf("raw Vanilla item_frame failed to load")
	}
	if fst, ok := srv1.ItemFrameState(frame.ID); !ok || fst.Item.ResolvedID() != "minecraft:nether_star" || fst.Rotation != 2 || !fst.Fixed {
		t.Fatalf("item_frame mismatch: ok=%v state=%+v", ok, fst)
	}

	// Verify Charged Creeper, Slime, Zombie equipment, Nether Magma Cube, End Shulker.
	creeper, ok := byUUID[creeperUUID]
	if !ok || !srv1.IsCreeperCharged(creeper.ID) {
		t.Fatalf("charged creeper mismatch: ok=%v charged=%v", ok, srv1.IsCreeperCharged(creeper.ID))
	}
	slime, ok := byUUID[slimeUUID]
	if !ok || srv1.SlimeSize(slime.ID) != 4 {
		t.Fatalf("slime mismatch: ok=%v size=%d", ok, srv1.SlimeSize(slime.ID))
	}
	zombie, ok := byUUID[zombieUUID]
	if !ok || srv1.MobEquipment(zombie.ID, EquipmentSlotMainHand).ResolvedID() != "minecraft:iron_sword" ||
		srv1.MobEquipment(zombie.ID, EquipmentSlotChest).ResolvedID() != "minecraft:golden_chestplate" ||
		srv1.MobEquipment(zombie.ID, EquipmentSlotHead).ResolvedID() != "minecraft:iron_helmet" {
		t.Fatalf("zombie HandItems/ArmorItems mismatch: ok=%v main=%s chest=%s head=%s",
			ok,
			srv1.MobEquipment(zombie.ID, EquipmentSlotMainHand).ResolvedID(),
			srv1.MobEquipment(zombie.ID, EquipmentSlotChest).ResolvedID(),
			srv1.MobEquipment(zombie.ID, EquipmentSlotHead).ResolvedID())
	}
	magma, ok := byUUID[magmaUUID]
	if !ok || magma.EffectiveDimension() != world.DimensionNether || srv1.SlimeSize(magma.ID) != 3 {
		t.Fatalf("nether magma_cube mismatch: ok=%v dim=%s size=%d", ok, magma.EffectiveDimension(), srv1.SlimeSize(magma.ID))
	}
	shulker, ok := byUUID[shulkerUUID]
	if !ok || shulker.EffectiveDimension() != world.DimensionEnd {
		t.Fatalf("end shulker mismatch: ok=%v dim=%s", ok, shulker.EffectiveDimension())
	}
	if sst, ok := srv1.GetShulkerState(shulker.ID); !ok || sst.Color != 10 || sst.Peek != 30 {
		t.Fatalf("shulker state mismatch: ok=%v state=%+v", ok, sst)
	}

	// 3. SaveAll() back to Vanilla Anvil entities/r.0.0.mca and verify exact Vanilla schema!
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	assertNoLeftoverTmpFilesUnder(t, worldDir)

	savedRoot := readRawVanillaRegionCompound(t, filepath.Join(worldDir, "entities"), 0, 0)
	if dv := nbtIntField(savedRoot, "DataVersion"); dv != world.CurrentDataVersion {
		t.Fatalf("saved entities/r.0.0.mca DataVersion = %d, want %d", dv, world.CurrentDataVersion)
	}
	if posTag, ok := savedRoot.Get("Position"); !ok || len(posTag.(nbt.IntArray)) != 2 {
		t.Fatalf("saved entities/r.0.0.mca missing valid Position IntArray")
	}
	savedList, ok := nbtListTag(savedRoot, "Entities")
	if !ok || len(savedList.Elems) != len(owEntities) {
		t.Fatalf("saved Overworld entity count = %d, want %d", len(savedList.Elems), len(owEntities))
	}
	// Verify saved zombie now uses MC 26.1.2 `equipment` compound and saved wolf uses `Owner` IntArray[4].
	foundSavedWolf, foundSavedZombie := false, false
	for _, el := range savedList.Elems {
		c := el.(*nbt.Compound)
		switch nbtStringField(c, "id") {
		case "minecraft:wolf":
			foundSavedWolf = true
			if _, ok := c.Get("UUID"); !ok {
				t.Fatalf("saved wolf missing UUID")
			}
			if _, ok := c.Get("Owner"); !ok {
				t.Fatalf("saved wolf missing Owner IntArray")
			}
			if _, ok := c.Get("equipment"); !ok {
				t.Fatalf("saved wolf missing 26.1.2 equipment compound")
			}
		case "minecraft:zombie":
			foundSavedZombie = true
			eqTag, ok := c.Get("equipment")
			if !ok {
				t.Fatalf("saved zombie missing 26.1.2 equipment compound")
			}
			eq := eqTag.(*nbt.Compound)
			if _, hasMain := eq.Get("mainhand"); !hasMain {
				t.Fatalf("saved zombie equipment missing mainhand")
			}
		}
	}
	if !foundSavedWolf || !foundSavedZombie {
		t.Fatalf("missing expected saved entities: wolf=%v zombie=%v", foundSavedWolf, foundSavedZombie)
	}

	// 4. Restart RegionIO server #2 and verify ZERO duplication across all 10 entities!
	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()
	totalCount := len(srv2.Entities().AppendAll(nil))
	wantTotal := len(owEntities) + 2 // +1 nether magma cube +1 end shulker
	if totalCount != wantTotal {
		t.Fatalf("after restart entity count = %d, want %d (zero duplication)", totalCount, wantTotal)
	}
}

func TestAnvilLegacyWorldEntitiesDatMigration(t *testing.T) {
	worldDir := t.TempDir()

	wolfUUID := OfflineUUID("LegacyWolf")
	ownerUUID := OfflineUUID("LegacyOwner")
	sheepUUID := OfflineUUID("LegacySheep")

	wolfUUIDBytes := make([]byte, 16)
	copy(wolfUUIDBytes, wolfUUID[:])
	ownerUUIDBytes := make([]byte, 16)
	copy(ownerUUIDBytes, ownerUUID[:])
	sheepUUIDBytes := make([]byte, 16)
	copy(sheepUUIDBytes, sheepUUID[:])

	legacyRoot := nbt.NewCompound().
		Set("Version", nbt.Int(1)).
		Set("Entities", nbt.List{
			ElemID: nbt.TagCompound,
			Elems: []nbt.Tag{
				nbt.NewCompound().
					Set("Type", nbt.String(MobTypeWolf)).
					Set("UUID", nbt.ByteArray(wolfUUIDBytes)).
					Set("Dimension", nbt.String(world.DimensionOverworld)).
					Set("X", nbt.Double(5.5)).
					Set("Y", nbt.Double(65.0)).
					Set("Z", nbt.Double(5.5)).
					Set("Health", nbt.Float(24.0)).
					Set("MaxHealth", nbt.Float(40.0)).
					Set("CustomName", nbt.String("LegacyRex")).
					Set("Tamed", nbt.Byte(1)).
					Set("Sitting", nbt.Byte(1)).
					Set("OwnerUUID", nbt.ByteArray(ownerUUIDBytes)).
					Set("WolfVariant", nbt.String("minecraft:woods")),
				nbt.NewCompound().
					Set("Type", nbt.String(MobTypeSheep)).
					Set("UUID", nbt.ByteArray(sheepUUIDBytes)).
					Set("Dimension", nbt.String(world.DimensionOverworld)).
					Set("X", nbt.Double(9.5)).
					Set("Y", nbt.Double(65.0)).
					Set("Z", nbt.Double(9.5)).
					Set("Health", nbt.Float(8.0)).
					Set("IsBaby", nbt.Byte(1)).
					Set("SheepColor", nbt.Byte(11)).
					Set("SheepSheared", nbt.Byte(1)),
			},
		})
	legacyPath := filepath.Join(worldDir, worldEntitiesFileName)
	if err := os.WriteFile(legacyPath, nbt.MarshalNamed("", legacyRoot), 0o644); err != nil {
		t.Fatalf("write legacy world_entities.dat: %v", err)
	}

	// Boot srv1: must migrate from legacy world_entities.dat automatically.
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)
	if got := len(srv1.Entities().AppendAll(nil)); got != 2 {
		t.Fatalf("migrated entity count = %d, want 2", got)
	}
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	_ = store1.Close()

	// Verify Anvil entities/r.0.0.mca was created, then remove legacy world_entities.dat.
	anvilPath := filepath.Join(worldDir, "entities", "r.0.0.mca")
	if _, err := os.Stat(anvilPath); err != nil {
		t.Fatalf("expected migrated %s to exist: %v", anvilPath, err)
	}
	if err := os.Remove(legacyPath); err != nil {
		t.Fatalf("remove legacy world_entities.dat: %v", err)
	}

	// Boot srv2: must now load both migrated entities strictly from entities/r.0.0.mca.
	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()
	byUUID := make(map[[16]byte]world.Entity)
	for _, e := range srv2.Entities().AppendAll(nil) {
		byUUID[e.UUID] = e
	}
	if w, ok := byUUID[wolfUUID]; !ok || srv2.GetMobCustomName2612(w.ID) != "LegacyRex" || srv2.WolfVariant(w.ID) != "minecraft:woods" {
		t.Fatalf("migrated wolf mismatch after Anvil reload: ok=%v", ok)
	}
	if sh, ok := byUUID[sheepUUID]; !ok || srv2.SheepColor(sh.ID) != 11 || !srv2.IsSheepSheared(sh.ID) || !srv2.IsMobBaby(sh.ID) {
		t.Fatalf("migrated sheep mismatch after Anvil reload: ok=%v", ok)
	}
}

func TestAnvilPOIsAllTypesMultiDimensionRoundTrip(t *testing.T) {
	worldDir := t.TempDir()
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	owCache := srv1.DimensionChunks(world.DimensionOverworld)
	netherCache := srv1.DimensionChunks(world.DimensionNether)
	endCache := srv1.DimensionChunks(world.DimensionEnd)

	// Place all required Vanilla POI blocks in Overworld chunk (0, 0) at y=65 (section "4").
	portalState, ok := world.BlockStateByName("minecraft:nether_portal", map[string]string{"axis": "x"})
	if !ok {
		t.Fatalf("failed to resolve nether_portal state")
	}
	owCache.SetBlock(1, 65, 1, portalState)
	owCache.RegisterPortalPOI(world.BlockPos{X: 1, Y: 65, Z: 1}, world.PortalAxisX)

	bedHead, ok := world.BlockStateByName("minecraft:red_bed", map[string]string{"facing": "north", "part": "head", "occupied": "false"})
	if !ok {
		t.Fatalf("failed to resolve red_bed head state")
	}
	owCache.SetBlock(2, 65, 1, bedHead)

	workstations := []struct {
		x       int
		block   string
		poiType string
	}{
		{3, "minecraft:blast_furnace", POITypeArmorer},
		{4, "minecraft:smoker", POITypeButcher},
		{5, "minecraft:cartography_table", POITypeCartographer},
		{6, "minecraft:brewing_stand", POITypeCleric},
		{7, "minecraft:composter", POITypeFarmer},
		{8, "minecraft:barrel", POITypeFisherman},
		{9, "minecraft:fletching_table", POITypeFletcher},
		{10, "minecraft:cauldron", POITypeLeatherworker},
		{11, "minecraft:lectern", POITypeLibrarian},
		{12, "minecraft:stonecutter", POITypeMason},
		{13, "minecraft:loom", POITypeShepherd},
		{14, "minecraft:smithing_table", POITypeToolsmith},
		{15, "minecraft:grindstone", POITypeWeaponsmith},
	}
	for _, ws := range workstations {
		st, ok := world.BlockStateByName(ws.block, nil)
		if !ok {
			t.Fatalf("failed to resolve workstation block %s", ws.block)
		}
		owCache.SetBlock(ws.x, 65, 2, st)
	}

	// Claim the lectern workstation (11, 65, 2) with a villager so its free_tickets becomes 0!
	vilID, err := srv1.SpawnVillager(11.5, 65.0, 3.5, VillagerProfessionNone, 1)
	if err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	if prof, claimed := srv1.ClaimVillagerWorkstation(vilID, world.DimensionOverworld, 11, 65, 2); !claimed || prof != VillagerProfessionLibrarian {
		t.Fatalf("ClaimVillagerWorkstation = (%q, %v), want (librarian, true)", prof, claimed)
	}

	// Place beehive, bee_nest, lodestone, lightning_rod in Overworld.
	extras := []struct {
		x       int
		block   string
		poiType string
	}{
		{3, "minecraft:beehive", POITypeBeehive},
		{4, "minecraft:bee_nest", POITypeBeeNest},
		{5, "minecraft:lodestone", POITypeLodestone},
		{6, "minecraft:lightning_rod", POITypeLightningRod},
	}
	for _, ex := range extras {
		st, ok := world.BlockStateByName(ex.block, nil)
		if !ok {
			t.Fatalf("failed to resolve block %s", ex.block)
		}
		owCache.SetBlock(ex.x, 65, 4, st)
	}

	// Nether portal POI in Nether (DIM-1/poi/r.0.0.mca).
	netherCache.SetBlock(4, 70, 4, portalState)
	netherCache.RegisterPortalPOI(world.BlockPos{X: 4, Y: 70, Z: 4}, world.PortalAxisX)

	// Lodestone POI in End (DIM1/poi/r.0.0.mca).
	lodeState, _ := world.BlockStateByName("minecraft:lodestone", nil)
	endCache.SetBlock(6, 65, 6, lodeState)

	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	assertNoLeftoverTmpFilesUnder(t, worldDir)

	// Verify exact Vanilla poi/r.0.0.mca schema in Overworld, Nether (DIM-1), and End (DIM1).
	for _, rel := range []string{
		filepath.Join("poi", "r.0.0.mca"),
		filepath.Join("DIM-1", "poi", "r.0.0.mca"),
		filepath.Join("DIM1", "poi", "r.0.0.mca"),
	} {
		if _, err := os.Stat(filepath.Join(worldDir, rel)); err != nil {
			t.Fatalf("expected %s to exist: %v", rel, err)
		}
	}
	owPOIRoot := readRawVanillaRegionCompound(t, filepath.Join(worldDir, "poi"), 0, 0)
	if dv := nbtIntField(owPOIRoot, "DataVersion"); dv != world.CurrentDataVersion {
		t.Fatalf("poi/r.0.0.mca DataVersion = %d, want %d", dv, world.CurrentDataVersion)
	}
	secTag, ok := owPOIRoot.Get("Sections")
	if !ok {
		t.Fatalf("poi/r.0.0.mca missing Sections")
	}
	sec4Raw, ok := secTag.(*nbt.Compound).Get("4")
	if !ok {
		t.Fatalf("poi/r.0.0.mca missing section \"4\" for Y=65")
	}
	sec4 := sec4Raw.(*nbt.Compound)
	if nbtByteField(sec4, "Valid") != 1 {
		t.Fatalf("section \"4\" Valid != 1")
	}

	// Remove data/portals.nbt to prove Nether portal POIs hydrate purely from poi/r.0.0.mca!
	_ = os.Remove(filepath.Join(worldDir, "data", "portals.nbt"))

	// Boot fresh server #2 and verify all POIs hydrated across all 3 dimensions!
	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()

	// Check Overworld portal POI hydrated into both s.pois AND chunk cache PortalPOIs.
	if rec, ok := srv2.POIAt(world.DimensionOverworld, 1, 65, 1); !ok || rec.Type != POITypeNetherPortal {
		t.Fatalf("Overworld portal POI mismatch: ok=%v rec=%+v", ok, rec)
	}
	if len(srv2.DimensionChunks(world.DimensionOverworld).PortalPOIs()) == 0 {
		t.Fatalf("expected Overworld cache.PortalPOIs() hydrated from poi/r.0.0.mca")
	}
	// Check Nether portal POI hydrated from DIM-1/poi/r.0.0.mca.
	if rec, ok := srv2.POIAt(world.DimensionNether, 4, 70, 4); !ok || rec.Type != POITypeNetherPortal {
		t.Fatalf("Nether portal POI mismatch: ok=%v rec=%+v", ok, rec)
	}
	if len(srv2.DimensionChunks(world.DimensionNether).PortalPOIs()) == 0 {
		t.Fatalf("expected Nether cache.PortalPOIs() hydrated from DIM-1/poi/r.0.0.mca")
	}
	// Check End lodestone POI hydrated from DIM1/poi/r.0.0.mca.
	if rec, ok := srv2.POIAt(world.DimensionEnd, 6, 65, 6); !ok || rec.Type != POITypeLodestone {
		t.Fatalf("End lodestone POI mismatch: ok=%v rec=%+v", ok, rec)
	}
	// Check bed (`minecraft:home`).
	if rec, ok := srv2.POIAt(world.DimensionOverworld, 2, 65, 1); !ok || rec.Type != POITypeHome || rec.FreeTickets != 1 {
		t.Fatalf("home bed POI mismatch: ok=%v rec=%+v", ok, rec)
	}
	// Check all 13 workstations + claimed librarian has FreeTickets == 0 while unclaimed have FreeTickets == 1!
	for _, ws := range workstations {
		rec, ok := srv2.POIAt(world.DimensionOverworld, ws.x, 65, 2)
		if !ok || rec.Type != ws.poiType {
			t.Fatalf("workstation %s POI mismatch: ok=%v rec=%+v", ws.poiType, ok, rec)
		}
		wantTickets := int32(1)
		if ws.poiType == POITypeLibrarian {
			wantTickets = 0
		}
		if rec.FreeTickets != wantTickets {
			t.Fatalf("workstation %s free_tickets = %d, want %d", ws.poiType, rec.FreeTickets, wantTickets)
		}
	}
	// Check beehive, bee_nest, lodestone, lightning_rod.
	for _, ex := range extras {
		rec, ok := srv2.POIAt(world.DimensionOverworld, ex.x, 65, 4)
		if !ok || rec.Type != ex.poiType {
			t.Fatalf("extra POI %s mismatch: ok=%v rec=%+v", ex.poiType, ok, rec)
		}
	}
	// Check FindNearestPOI query.
	nearest, found := srv2.FindNearestPOI(world.DimensionOverworld, POITypeLightningRod, 0, 65, 0, 32)
	if !found || nearest.X != 6 || nearest.Y != 65 || nearest.Z != 4 {
		t.Fatalf("FindNearestPOI(lightning_rod) = (%+v, %v), want (6,65,4)", nearest, found)
	}
}

func TestAnvilPOIAndEntityDeletionClearsStaleAndPreservesFallingBlocks(t *testing.T) {
	worldDir := t.TempDir()
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	owCache := srv1.DimensionChunks(world.DimensionOverworld)
	lodeState, ok := world.BlockStateByName("minecraft:lodestone", nil)
	if !ok {
		t.Fatalf("failed to resolve lodestone state")
	}
	owCache.SetBlock(5, 65, 5, lodeState)

	// Spawn a sheep and save once so chunk (0,0) has both a lodestone POI and a sheep entity.
	sheepID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 5.5, 65.0, 5.5, MobTypeSheep)
	if err != nil {
		t.Fatalf("SpawnMob sheep: %v", err)
	}
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll #1: %v", err)
	}

	// Break the lodestone block and remove the sheep, then SaveAll -> clears both stale records.
	owCache.SetBlock(5, 65, 5, world.StateAir)
	srv1.Entities().Remove(sheepID)
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll #2: %v", err)
	}

	// Inject a falling_block into entities/r.0.0.mca (as Store.SaveChunk does), then save/remove
	// a wolf via SaveWorldEntitiesToAnvil to verify falling_block entities are always preserved.
	if err := store1.SaveChunkEntitiesNBT(0, 0, []nbt.Compound{
		*world.EncodeFallingBlockEntityNBT(world.FallingBlockEntitySnapshot{
			BlockState: world.StateSand,
			X:          4.5,
			Y:          70.0,
			Z:          4.5,
			Time:       3,
			DropItem:   true,
		}),
	}); err != nil {
		t.Fatalf("inject falling_block: %v", err)
	}
	wolfID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 6.5, 65.0, 6.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMob wolf: %v", err)
	}
	if err := srv1.SaveWorldEntitiesToAnvil(); err != nil {
		t.Fatalf("SaveWorldEntitiesToAnvil (with wolf): %v", err)
	}
	if entsMid, foundMid, err := store1.LoadChunkEntitiesNBT(0, 0); err != nil || !foundMid || len(entsMid) != 2 {
		t.Fatalf("expected 2 entities (falling_block + wolf), got len=%d found=%v err=%v", len(entsMid), foundMid, err)
	}
	srv1.Entities().Remove(wolfID)
	if err := srv1.SaveWorldEntitiesToAnvil(); err != nil {
		t.Fatalf("SaveWorldEntitiesToAnvil (after wolf removed): %v", err)
	}

	srv1.Close()
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	assertNoLeftoverTmpFilesUnder(t, worldDir)

	// Reopen store directly: sheep must be gone, falling_block must be preserved, lodestone POI must be cleared!
	storeCheck, err := world.NewStore(worldDir)
	if err != nil {
		t.Fatalf("NewStore check: %v", err)
	}
	ents, foundE, err := storeCheck.LoadChunkEntitiesNBT(0, 0)
	if err != nil || !foundE {
		t.Fatalf("LoadChunkEntitiesNBT(0,0): found=%v err=%v", foundE, err)
	}
	if len(ents) != 1 {
		t.Fatalf("expected only 1 preserved falling_block entity, got %d", len(ents))
	}
	if _, isFB := world.DecodeFallingBlockEntityNBT(&ents[0]); !isFB {
		t.Fatalf("remaining entity is not falling_block: %v", ents[0].Keys())
	}
	pois, foundP, err := storeCheck.LoadChunkPOIs(0, 0)
	if err != nil || !foundP || len(pois) != 0 {
		t.Fatalf("expected cleared POI chunk (0,0), got len=%d found=%v err=%v", len(pois), foundP, err)
	}
	_ = storeCheck.Close()
}
