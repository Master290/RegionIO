package server

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"regionio/internal/world"
)

func newPersistentFlatTestServer(t *testing.T, worldDir string) (*Server, *world.Store) {
	t.Helper()
	store, err := world.NewStoreForSeed(worldDir, 20260401)
	if err != nil {
		t.Fatalf("NewStoreForSeed: %v", err)
	}
	cache := world.NewCacheWithLimit(-1, world.GenerateFlat, store, 0)
	cache.SetPersistGenerated(true)
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	cfg.WorldSeed = 20260401
	srv, err := NewWithCacheAndStore(cfg, cache, store)
	if err != nil {
		_ = store.Close()
		t.Fatalf("NewWithCacheAndStore: %v", err)
	}
	return srv, store
}

func assertNoLeftoverTmpFilesUnder(t *testing.T, root string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".tmp.") {
			t.Errorf("leftover temp file found after SaveAll: %s", p)
		}
		return nil
	}); err != nil {
		t.Fatalf("WalkDir(%s): %v", root, err)
	}
}

func TestVanillaPersistenceBeesBrushablesTrialVaultsRoundTrip(t *testing.T) {
	worldDir := t.TempDir()
	dim := world.DimensionOverworld

	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	// 1. Bee + Beehive with occupants and flower pos.
	nestState, ok := world.BlockStateIDByProperties("minecraft:bee_nest", map[string]string{
		"facing":      "north",
		"honey_level": "2",
	})
	if !ok {
		t.Fatalf("failed to resolve bee_nest block state")
	}
	srv1.Chunks().SetBlock(12, 65, 12, nestState)
	srv1.SetBeehiveFlowerPos(dim, 12, 65, 12, 14, 65, 14)
	mgr1 := srv1.BeeStates()
	mgr1.mu.Lock()
	hiveKey := beeHivePosKey{Dimension: dim, X: 12, Y: 65, Z: 12}
	hiveBE := mgr1.hives[hiveKey]
	if hiveBE == nil {
		hiveBE = &BeehiveBlockEntity{
			Dimension: dim,
			X:         12,
			Y:         65,
			Z:         12,
			BlockName: "minecraft:bee_nest",
		}
		mgr1.hives[hiveKey] = hiveBE
	}
	hiveBE.Occupants = []BeehiveOccupant{
		{TypeName: MobTypeBee, MinOccupationTicks: 600, TicksInHive: 120, HasNectar: true, CustomName: "BuzzOne"},
	}
	mgr1.mu.Unlock()

	beeID, err := srv1.SpawnBee(dim, 13.5, 66.0, 13.5, false)
	if err != nil || beeID <= 0 {
		t.Fatalf("SpawnBee: id=%d err=%v", beeID, err)
	}
	srv1.SetBeeCustomName(beeID, "QueenBee")
	mgr1.mu.Lock()
	if bst := mgr1.bees[beeID]; bst != nil {
		bst.HasNectar = true
		bst.HasHivePos = true
		bst.HiveDimension = dim
		bst.HiveX, bst.HiveY, bst.HiveZ = 12, 65, 12
	}
	mgr1.mu.Unlock()

	// 2. Brushable block (suspicious_sand) with buried sherd + dusted stage.
	suspSand, ok := world.BlockStateByName("minecraft:suspicious_sand", map[string]string{"dusted": "2"})
	if !ok {
		t.Fatalf("failed to resolve suspicious_sand state")
	}
	srv1.Chunks().SetBlock(20, 65, 20, suspSand)
	sherd := world.NewNamedItemStack("minecraft:archer_pottery_sherd", 1)
	srv1.PlaceBrushableBlockWithItemAt(dim, 20, 65, 20, "minecraft:suspicious_sand", sherd, ItemMeta{}, "", 0)
	bsStore := srv1.brushableStore()
	bsStore.mu.Lock()
	if bbe := bsStore.blocks[hopperBlockKey{dim: dim, x: 20, y: 65, z: 20}]; bbe != nil {
		bbe.Dusted = 2
	}
	bsStore.mu.Unlock()

	// 3. Trial Spawner + Ominous Vault.
	sx, sy, sz := 28, 65, 28
	vx, vy, vz := 30, 65, 28
	srv1.Chunks().SetBlock(sx, sy, sz, MakeTrialSpawnerBlockState(TrialSpawnerStateCooldown, true))
	srv1.ConfigureTrialSpawnerAt(dim, sx, sy, sz, "minecraft:trial_chamber/breeze/normal", "minecraft:trial_chamber/breeze/ominous", "minecraft:breeze")
	tv1 := srv1.trialVaultState()
	tv1.mu.Lock()
	if sp := tv1.spawners[makeBrewingKey(dim, sx, sy, sz)]; sp != nil {
		sp.Ominous = true
		sp.CooldownTicksRemaining = 12345
		sp.DetectedPlayers = []string{"alice"}
	}
	tv1.mu.Unlock()

	srv1.Chunks().SetBlock(vx, vy, vz, MakeVaultBlockState(VaultStateInactive, "east", true))
	srv1.ApplyTrialOrVaultStructureBlockEntity(dim, world.StructureBlockEntity{
		ID:        "minecraft:vault",
		X:         vx,
		Y:         vy,
		Z:         vz,
		LootTable: DefaultVaultOminousLootTable,
		KeyItem:   ItemOminousTrialKey,
	})
	tv1.mu.Lock()
	if v := tv1.vaults[makeBrewingKey(dim, vx, vy, vz)]; v != nil {
		v.Ominous = true
		v.RewardedPlayers = []string{"alice"}
	}
	tv1.mu.Unlock()

	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	_ = store1.Close()

	assertNoLeftoverTmpFilesUnder(t, worldDir)

	// Restart server #2 (newServerState must load all three automatically).
	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()

	// Verify Bee + Beehive (and ZERO duplication).
	var beeCount int
	var restoredBeeID int32
	for _, e := range srv2.Entities().AppendAll(nil) {
		if canonicalResourceName(e.TypeName) == MobTypeBee {
			beeCount++
			restoredBeeID = e.ID
		}
	}
	if beeCount != 1 {
		t.Fatalf("restored bee count = %d, want 1 (zero duplication)", beeCount)
	}
	if gotName := srv2.BeeCustomName(restoredBeeID); gotName != "QueenBee" {
		t.Fatalf("restored bee custom name = %q, want QueenBee", gotName)
	}
	if bst, ok := srv2.BeeStateFor(restoredBeeID); !ok || !bst.HasNectar || !bst.HasHivePos || bst.HiveX != 12 || bst.HiveZ != 12 {
		t.Fatalf("restored bee state mismatch: ok=%v state=%+v", ok, bst)
	}
	if occ := srv2.BeehiveOccupantCount(dim, 12, 65, 12); occ != 1 {
		t.Fatalf("restored beehive occupants = %d, want 1", occ)
	}
	if fx, fy, fz, ok := srv2.BeehiveFlowerPos(dim, 12, 65, 12); !ok || fx != 14 || fy != 65 || fz != 14 {
		t.Fatalf("restored beehive flower pos = (%d,%d,%d, ok=%v), want (14,65,14, true)", fx, fy, fz, ok)
	}

	// Verify Brushable block.
	gotBrush, ok := srv2.GetBrushableBlockAt(dim, 20, 65, 20)
	if !ok || gotBrush == nil {
		t.Fatalf("expected restored brushable block at (20,65,20)")
	}
	if gotBrush.Item.ResolvedID() != "minecraft:archer_pottery_sherd" || gotBrush.Dusted != 2 {
		t.Fatalf("restored brushable block = %+v, want archer_pottery_sherd dusted=2", gotBrush)
	}

	// Verify Trial Spawner & Vault.
	gotSpawner := srv2.EnsureTrialSpawnerAt(dim, sx, sy, sz)
	if gotSpawner == nil || !gotSpawner.Ominous || gotSpawner.CooldownTicksRemaining != 12345 || gotSpawner.SpawnerEntityID != "minecraft:breeze" {
		t.Fatalf("restored trial spawner mismatch: %+v", gotSpawner)
	}
	gotVault := srv2.EnsureVaultAt(dim, vx, vy, vz)
	if gotVault == nil || !gotVault.Ominous || len(gotVault.RewardedPlayers) != 1 || gotVault.RewardedPlayers[0] != "alice" {
		t.Fatalf("restored vault mismatch: %+v", gotVault)
	}

	// Second save + restart cycle verifies idempotency (still 1 bee, zero dupes).
	if err := srv2.SaveAll(); err != nil {
		t.Fatalf("srv2.SaveAll: %v", err)
	}
	assertNoLeftoverTmpFilesUnder(t, worldDir)

	srv3, store3 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv3.Close()
		_ = store3.Close()
	}()
	beeCount3 := 0
	for _, e := range srv3.Entities().AppendAll(nil) {
		if canonicalResourceName(e.TypeName) == MobTypeBee {
			beeCount3++
		}
	}
	if beeCount3 != 1 {
		t.Fatalf("after second restart bee count = %d, want 1", beeCount3)
	}
}

func TestVanillaPersistenceWorldEntitiesRoundTripNoDuplication(t *testing.T) {
	worldDir := t.TempDir()
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	ownerProfile := Profile{UUID: OfflineUUID("PetOwner"), Name: "PetOwner"}
	owner, err := srv1.RegisterPlayer(ownerProfile, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}

	// 1. Tamed Wolf (variant, armor, sitting, collar, damaged HP, custom name + visible, persistent).
	wolfID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 10.5, 65.0, 10.5, MobTypeWolf)
	if err != nil {
		t.Fatalf("SpawnMob wolf: %v", err)
	}
	srv1.Entities().Update(wolfID, func(e *world.Entity) {
		e.Yaw = 45.0
		e.Pitch = -12.5
	})
	srv1.TameMob(wolfID, owner)
	srv1.SetMobSitting(wolfID, true)
	srv1.SetWolfVariant(wolfID, "minecraft:black")
	srv1.SetWolfArmor(wolfID, world.NewNamedItemStack("minecraft:wolf_armor", 1))
	srv1.SetMobCustomName2612(wolfID, "Rex")
	srv1.SetMobCustomNameVisible2612(wolfID, true)
	srv1.SetMobPersistenceRequired2612(wolfID, true)
	srv1.SetMobHealth(wolfID, 27.5)

	// 2. Tamed Cat + Tamed Parrot.
	catID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 12.5, 65.0, 10.5, MobTypeCat)
	if err != nil {
		t.Fatalf("SpawnMob cat: %v", err)
	}
	srv1.TameMob(catID, owner)
	srv1.SetMobSitting(catID, true)
	srv1.SetCatVariant(catID, "minecraft:calico")

	parrotID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 14.5, 65.0, 10.5, MobTypeParrot)
	if err != nil {
		t.Fatalf("SpawnMob parrot: %v", err)
	}
	srv1.TameMob(parrotID, owner)
	srv1.SetMobSitting(parrotID, true)
	srv1.SetParrotVariant(parrotID, 3)

	// 3. Fox (snow variant, sitting, trusted player, held item) & Allay (liked player, held item).
	foxID, err := srv1.SpawnFox(world.DimensionOverworld, 16.5, 65.0, 10.5, false)
	if err != nil {
		t.Fatalf("SpawnFox: %v", err)
	}
	srv1.SetFoxVariant(foxID, FoxVariantSnow)
	srv1.AddFoxTrustedPlayer(foxID, ownerProfile.UUID)
	srv1.SetFoxHeldItem(foxID, world.NewNamedItemStack("minecraft:sweet_berries", 1))
	wm := srv1.wildPetMgr()
	wm.mu.Lock()
	if fst := wm.foxes[foxID]; fst != nil {
		fst.Flags |= FoxFlagSitting
	}
	wm.mu.Unlock()

	allayID, err := srv1.SpawnAllay(world.DimensionOverworld, 18.5, 66.0, 10.5)
	if err != nil {
		t.Fatalf("SpawnAllay: %v", err)
	}
	am := srv1.allayManager()
	am.mu.Lock()
	if ast := am.allays[allayID]; ast != nil {
		ast.HasLikedPlayer = true
		ast.LikedPlayerUUID = ownerProfile.UUID
		ast.HeldItem = world.NewNamedItemStack("minecraft:diamond", 1)
	}
	am.mu.Unlock()

	// 4. Sheep (blue wool, sheared, baby), Slime (size 4), Magma Cube in Nether (size 3),
	//    Phantom (size 5), Shulker in End (color 10), Frog, Axolotl, Rabbit, Panda, Mooshroom, Charged Creeper.
	sheepID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 20.5, 65.0, 10.5, MobTypeSheep)
	if err != nil {
		t.Fatalf("SpawnMob sheep: %v", err)
	}
	srv1.SetSheepColor(sheepID, 11) // blue
	srv1.SetSheepSheared(sheepID, true)
	srv1.SetMobBaby(sheepID, true)

	slimeID, err := srv1.SpawnSlime(world.DimensionOverworld, 22.5, 65.0, 10.5, 4)
	if err != nil {
		t.Fatalf("SpawnSlime: %v", err)
	}
	_ = slimeID

	_, err = srv1.SpawnMagmaCube(world.DimensionNether, 5.5, 70.0, 5.5, 3)
	if err != nil {
		t.Fatalf("SpawnMagmaCube: %v", err)
	}

	phantomID, err := srv1.SpawnPhantom(world.DimensionOverworld, 24.5, 80.0, 10.5, nil)
	if err != nil {
		t.Fatalf("SpawnPhantom: %v", err)
	}
	srv1.SetPhantomSize(phantomID, 5)

	_, err = srv1.SpawnShulkerWithFaceAndColor(world.DimensionEnd, 8.5, 65.0, 8.5, 0, 10)
	if err != nil {
		t.Fatalf("SpawnShulker: %v", err)
	}

	_, err = srv1.SpawnFrog(world.DimensionOverworld, 26.5, 65.0, 10.5, FrogVariantCold)
	if err != nil {
		t.Fatalf("SpawnFrog: %v", err)
	}
	axolotlID, err := srv1.SpawnAxolotl(world.DimensionOverworld, 28.5, 65.0, 10.5, AxolotlVariantBlue, false)
	if err != nil {
		t.Fatalf("SpawnAxolotl: %v", err)
	}
	_ = axolotlID

	_, err = srv1.SpawnRabbit(world.DimensionOverworld, 30.5, 65.0, 10.5, false, RabbitVariantGold, nil)
	if err != nil {
		t.Fatalf("SpawnRabbit: %v", err)
	}
	_, err = srv1.SpawnPanda(world.DimensionOverworld, 32.5, 65.0, 10.5, false, PandaGeneBrown, PandaGeneBrown, nil)
	if err != nil {
		t.Fatalf("SpawnPanda: %v", err)
	}
	_, err = srv1.SpawnMooshroom(world.DimensionOverworld, 34.5, 65.0, 10.5, MooshroomVariantBrown, false)
	if err != nil {
		t.Fatalf("SpawnMooshroom: %v", err)
	}

	creeperID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 36.5, 65.0, 10.5, MobTypeCreeper)
	if err != nil {
		t.Fatalf("SpawnMob creeper: %v", err)
	}
	srv1.SetCreeperCharged(creeperID, true)

	// 5. Golems, Elder Guardian, and Equipped Named Zombie.
	_, err = srv1.SpawnIronGolem(world.DimensionOverworld, 38.5, 65.0, 10.5, true)
	if err != nil {
		t.Fatalf("SpawnIronGolem: %v", err)
	}
	cgID, err := srv1.SpawnCopperGolem(world.DimensionOverworld, 40.5, 65.0, 10.5, "north")
	if err != nil {
		t.Fatalf("SpawnCopperGolem: %v", err)
	}
	srv1.SetCopperGolemState(cgID, world.CopperStageOxidized, true, "sitting")

	_, err = srv1.SpawnElderGuardian(world.DimensionOverworld, 42.5, 65.0, 10.5)
	if err != nil {
		t.Fatalf("SpawnElderGuardian: %v", err)
	}

	zombieID, err := srv1.SpawnMobInDimension(world.DimensionOverworld, 44.5, 65.0, 10.5, "minecraft:zombie")
	if err != nil {
		t.Fatalf("SpawnMob zombie: %v", err)
	}
	srv1.SetMobCustomName2612(zombieID, "CaptainUndead")
	srv1.SetMobPersistenceRequired2612(zombieID, true)
	srv1.SetMobEquipment(zombieID, EquipmentSlotMainHand, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	srv1.SetMobEquipment(zombieID, EquipmentSlotHead, world.NewNamedItemStack("minecraft:iron_helmet", 1))
	srv1.SetMobEquipment(zombieID, EquipmentSlotChest, world.NewNamedItemStack("minecraft:diamond_chestplate", 1))

	// 6. Specialized-loader entity families (MUST NOT duplicate on reload!).
	if _, err := srv1.SpawnVillager(50.5, 65.0, 10.5, VillagerProfessionLibrarian, 2); err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	if _, err := srv1.SpawnWarden(world.DimensionOverworld, 54.5, 65.0, 10.5, false); err != nil {
		t.Fatalf("SpawnWarden: %v", err)
	}
	if _, err := srv1.SpawnBee(world.DimensionOverworld, 56.5, 66.0, 10.5, false); err != nil {
		t.Fatalf("SpawnBee: %v", err)
	}
	if id, _ := srv1.SpawnVehicle(world.DimensionOverworld, "minecraft:oak_boat", 58.5, 65.0, 10.5, 0); id <= 0 {
		t.Fatalf("SpawnVehicle failed")
	}

	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	_ = store1.Close()

	assertNoLeftoverTmpFilesUnder(t, worldDir)

	// Reload into fresh server #2.
	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()

	byType := make(map[string][]world.Entity)
	for _, e := range srv2.Entities().AppendAll(nil) {
		norm := canonicalResourceName(e.TypeName)
		byType[norm] = append(byType[norm], e)
	}

	// Verify specialized entity families have ZERO duplication.
	for _, specType := range []string{MobTypeVillager, MobTypeWarden, MobTypeBee, "minecraft:oak_boat"} {
		if len(byType[specType]) != 1 {
			t.Fatalf("specialized entity %s count = %d, want 1 (zero duplication)", specType, len(byType[specType]))
		}
	}

	// Verify Wolf.
	if len(byType[MobTypeWolf]) != 1 {
		t.Fatalf("restored wolf count = %d, want 1", len(byType[MobTypeWolf]))
	}
	wolf := byType[MobTypeWolf][0]
	if math.Abs(float64(wolf.Yaw-45.0)) > 0.01 || math.Abs(float64(wolf.Pitch-(-12.5))) > 0.01 {
		t.Fatalf("wolf orientation = (yaw=%v, pitch=%v), want (45, -12.5)", wolf.Yaw, wolf.Pitch)
	}
	if hp := srv2.MobHealth(wolf.ID); math.Abs(float64(hp-27.5)) > 0.01 {
		t.Fatalf("wolf health = %v, want 27.5", hp)
	}
	if srv2.GetMobCustomName2612(wolf.ID) != "Rex" || !srv2.GetMobCustomNameVisible2612(wolf.ID) || !srv2.IsMobPersistenceRequired2612(wolf.ID) {
		t.Fatalf("wolf meta mismatch: name=%q visible=%v persistent=%v",
			srv2.GetMobCustomName2612(wolf.ID), srv2.GetMobCustomNameVisible2612(wolf.ID), srv2.IsMobPersistenceRequired2612(wolf.ID))
	}
	if tst, ok := srv2.GetTamedMobState(wolf.ID); !ok || !tst.Tamed || !tst.Sitting || tst.OwnerUUID != ownerProfile.UUID {
		t.Fatalf("wolf tamed state mismatch: ok=%v state=%+v", ok, tst)
	}
	if srv2.WolfVariant(wolf.ID) != "minecraft:black" {
		t.Fatalf("wolf variant = %q, want minecraft:black", srv2.WolfVariant(wolf.ID))
	}
	if srv2.WolfArmor(wolf.ID).ResolvedID() != "minecraft:wolf_armor" {
		t.Fatalf("wolf armor = %q, want minecraft:wolf_armor", srv2.WolfArmor(wolf.ID).ResolvedID())
	}

	// Verify Cat & Parrot.
	if len(byType[MobTypeCat]) != 1 {
		t.Fatalf("restored cat count = %d, want 1", len(byType[MobTypeCat]))
	}
	cat := byType[MobTypeCat][0]
	if tst, ok := srv2.GetTamedMobState(cat.ID); !ok || !tst.Tamed || !tst.Sitting || tst.OwnerUUID != ownerProfile.UUID {
		t.Fatalf("cat tamed state mismatch: %+v", tst)
	}
	if srv2.CatVariant(cat.ID) != "minecraft:calico" {
		t.Fatalf("cat variant = %q, want minecraft:calico", srv2.CatVariant(cat.ID))
	}

	if len(byType[MobTypeParrot]) != 1 {
		t.Fatalf("restored parrot count = %d, want 1", len(byType[MobTypeParrot]))
	}
	parrot := byType[MobTypeParrot][0]
	if tst, ok := srv2.GetTamedMobState(parrot.ID); !ok || !tst.Tamed || !tst.Sitting || tst.OwnerUUID != ownerProfile.UUID {
		t.Fatalf("parrot tamed state mismatch: %+v", tst)
	}
	if srv2.ParrotVariant(parrot.ID) != 3 {
		t.Fatalf("parrot variant = %d, want 3", srv2.ParrotVariant(parrot.ID))
	}

	// Verify Fox & Allay.
	if len(byType[MobTypeFox]) != 1 {
		t.Fatalf("restored fox count = %d, want 1", len(byType[MobTypeFox]))
	}
	fox := byType[MobTypeFox][0]
	if fst, ok := srv2.GetFoxState(fox.ID); !ok || fst.Variant != FoxVariantSnow || (fst.Flags&FoxFlagSitting) == 0 ||
		!srv2.IsFoxTrustingPlayer(fox.ID, ownerProfile.UUID) || fst.HeldItem.ResolvedID() != "minecraft:sweet_berries" {
		t.Fatalf("fox state mismatch: ok=%v state=%+v", ok, fst)
	}

	if len(byType[MobTypeAllay]) != 1 {
		t.Fatalf("restored allay count = %d, want 1", len(byType[MobTypeAllay]))
	}
	allay := byType[MobTypeAllay][0]
	if ast, ok := srv2.GetAllayState(allay.ID); !ok || !ast.HasLikedPlayer || ast.LikedPlayerUUID != ownerProfile.UUID ||
		ast.HeldItem.ResolvedID() != "minecraft:diamond" {
		t.Fatalf("allay state mismatch: ok=%v state=%+v", ok, ast)
	}

	// Verify Sheep, Slime, Magma Cube (Nether), Phantom, Shulker (End).
	if len(byType[MobTypeSheep]) != 1 {
		t.Fatalf("restored sheep count = %d, want 1", len(byType[MobTypeSheep]))
	}
	sheep := byType[MobTypeSheep][0]
	if srv2.SheepColor(sheep.ID) != 11 || !srv2.IsSheepSheared(sheep.ID) || !srv2.IsMobBaby(sheep.ID) {
		t.Fatalf("sheep mismatch: color=%d sheared=%v baby=%v", srv2.SheepColor(sheep.ID), srv2.IsSheepSheared(sheep.ID), srv2.IsMobBaby(sheep.ID))
	}

	if len(byType[MobTypeSlime]) != 1 || srv2.SlimeSize(byType[MobTypeSlime][0].ID) != 4 {
		t.Fatalf("slime mismatch: ents=%+v", byType[MobTypeSlime])
	}
	if len(byType[MobTypeMagmaCube]) != 1 || byType[MobTypeMagmaCube][0].EffectiveDimension() != world.DimensionNether ||
		srv2.SlimeSize(byType[MobTypeMagmaCube][0].ID) != 3 {
		t.Fatalf("magma cube mismatch: ents=%+v", byType[MobTypeMagmaCube])
	}
	if len(byType[MobTypePhantom]) != 1 {
		t.Fatalf("phantom missing")
	}
	if pst, ok := srv2.GetPhantomState(byType[MobTypePhantom][0].ID); !ok || pst.Size != 5 {
		t.Fatalf("phantom size mismatch: ok=%v state=%+v", ok, pst)
	}
	if len(byType[MobTypeShulker]) != 1 || byType[MobTypeShulker][0].EffectiveDimension() != world.DimensionEnd {
		t.Fatalf("shulker mismatch: ents=%+v", byType[MobTypeShulker])
	}
	if sst, ok := srv2.GetShulkerState(byType[MobTypeShulker][0].ID); !ok || sst.Color != 10 {
		t.Fatalf("shulker color mismatch: ok=%v state=%+v", ok, sst)
	}

	// Verify Frog, Axolotl, Rabbit, Panda, Mooshroom, Charged Creeper.
	if fst, ok := srv2.GetFrogState(byType[MobTypeFrog][0].ID); !ok || fst.Variant != FrogVariantCold {
		t.Fatalf("frog variant mismatch: ok=%v state=%+v", ok, fst)
	}
	if ast, ok := srv2.GetAxolotlState(byType[MobTypeAxolotl][0].ID); !ok || ast.Variant != AxolotlVariantBlue {
		t.Fatalf("axolotl variant mismatch: ok=%v state=%+v", ok, ast)
	}
	if rst, ok := srv2.GetRabbitState(byType[MobTypeRabbit][0].ID); !ok || rst.Variant != RabbitVariantGold {
		t.Fatalf("rabbit variant mismatch: ok=%v state=%+v", ok, rst)
	}
	if pst, ok := srv2.GetPandaState(byType[MobTypePanda][0].ID); !ok || pst.MainGene != PandaGeneBrown || pst.HiddenGene != PandaGeneBrown {
		t.Fatalf("panda genes mismatch: ok=%v state=%+v", ok, pst)
	}
	if srv2.MooshroomVariant(byType[MobTypeMooshroom][0].ID) != MooshroomVariantBrown {
		t.Fatalf("mooshroom variant = %d, want brown", srv2.MooshroomVariant(byType[MobTypeMooshroom][0].ID))
	}
	if !srv2.IsCreeperCharged(byType[MobTypeCreeper][0].ID) {
		t.Fatalf("expected restored creeper to remain charged")
	}

	// Verify Golems, Elder Guardian, and Equipped Zombie.
	if len(byType[MobTypeIronGolem]) != 1 || !srv2.IsIronGolemPlayerCreated(byType[MobTypeIronGolem][0].ID) {
		t.Fatalf("iron golem mismatch")
	}
	if len(byType[MobTypeCopperGolem]) != 1 {
		t.Fatalf("copper golem missing")
	}
	if cgst, ok := srv2.GetCopperGolemState(byType[MobTypeCopperGolem][0].ID); !ok || cgst.OxidationStage != world.CopperStageOxidized || !cgst.Waxed {
		t.Fatalf("copper golem state mismatch: ok=%v state=%+v", ok, cgst)
	}
	if len(byType[MobTypeElderGuardian]) != 1 {
		t.Fatalf("elder guardian missing")
	}
	if len(byType["minecraft:zombie"]) != 1 {
		t.Fatalf("zombie missing")
	}
	z := byType["minecraft:zombie"][0]
	if srv2.GetMobCustomName2612(z.ID) != "CaptainUndead" {
		t.Fatalf("zombie custom name = %q, want CaptainUndead", srv2.GetMobCustomName2612(z.ID))
	}
	if srv2.MobEquipment(z.ID, EquipmentSlotMainHand).ResolvedID() != "minecraft:diamond_sword" ||
		srv2.MobEquipment(z.ID, EquipmentSlotHead).ResolvedID() != "minecraft:iron_helmet" ||
		srv2.MobEquipment(z.ID, EquipmentSlotChest).ResolvedID() != "minecraft:diamond_chestplate" {
		t.Fatalf("zombie equipment mismatch: main=%s head=%s chest=%s",
			srv2.MobEquipment(z.ID, EquipmentSlotMainHand).ResolvedID(),
			srv2.MobEquipment(z.ID, EquipmentSlotHead).ResolvedID(),
			srv2.MobEquipment(z.ID, EquipmentSlotChest).ResolvedID())
	}

	// Calling LoadWorldEntitiesFile again must not duplicate any entity (UUID deduplication).
	beforeReloadCount := len(srv2.Entities().AppendAll(nil))
	if err := srv2.LoadWorldEntitiesFile(); err != nil {
		t.Fatalf("repeated LoadWorldEntitiesFile: %v", err)
	}
	afterReloadCount := len(srv2.Entities().AppendAll(nil))
	if afterReloadCount != beforeReloadCount {
		t.Fatalf("repeated LoadWorldEntitiesFile duplicated entities: before=%d after=%d", beforeReloadCount, afterReloadCount)
	}
}

func TestVanillaPersistenceServerCloseAwaitsStopSpawningRaceFree(t *testing.T) {
	// 1. Direct srv.Close() while StartSpawning is active must await entityTickLoop exit.
	worldDir1 := t.TempDir()
	srv1, store1 := newPersistentFlatTestServer(t, worldDir1)
	ctx1, cancel1 := context.WithCancel(context.Background())
	srv1.SetStopFunc(cancel1)
	srv1.StartSpawning(ctx1, nil)
	if !srv1.IsSpawningActive() {
		t.Fatalf("expected IsSpawningActive() == true after StartSpawning")
	}
	time.Sleep(80 * time.Millisecond)
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	if srv1.IsSpawningActive() {
		t.Fatalf("expected IsSpawningActive() == false immediately after Server.Close()")
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// 2. Explicit main.go shutdown ordering: cancel -> StopSpawning -> SaveAll -> Close -> Store.Close.
	worldDir2 := t.TempDir()
	srv2, store2 := newPersistentFlatTestServer(t, worldDir2)
	ctx2, cancel2 := context.WithCancel(context.Background())
	srv2.SetStopFunc(cancel2)
	srv2.StartSpawning(ctx2, nil)
	time.Sleep(80 * time.Millisecond)
	cancel2()
	srv2.StopSpawning()
	if srv2.IsSpawningActive() {
		t.Fatalf("expected IsSpawningActive() == false after StopSpawning()")
	}
	if err := srv2.SaveAll(); err != nil {
		t.Fatalf("srv2.SaveAll: %v", err)
	}
	srv2.Close()
	if err := store2.Close(); err != nil {
		t.Fatalf("store2.Close: %v", err)
	}
	assertNoLeftoverTmpFilesUnder(t, worldDir2)
}

func TestFurnaceDimensionAwareSmeltingPersistenceUIAndDrops(t *testing.T) {
	worldDir := t.TempDir()
	srv1, store1 := newPersistentFlatTestServer(t, worldDir)

	furnaceState, ok := world.BlockStateIDByProperties("minecraft:furnace", map[string]string{"facing": "north", "lit": "false"})
	if !ok {
		t.Fatalf("failed to resolve minecraft:furnace state")
	}
	blastState, ok := world.BlockStateIDByProperties("minecraft:blast_furnace", map[string]string{"facing": "east", "lit": "false"})
	if !ok {
		t.Fatalf("failed to resolve minecraft:blast_furnace state")
	}
	smokerState, ok := world.BlockStateIDByProperties("minecraft:smoker", map[string]string{"facing": "south", "lit": "false"})
	if !ok {
		t.Fatalf("failed to resolve minecraft:smoker state")
	}

	// Place three furnaces at the EXACT SAME (10, 65, 10) coordinate in Overworld, Nether, and End.
	fx, fy, fz := 10, 65, 10
	owCache := srv1.DimensionChunks(world.DimensionOverworld)
	netherCache := srv1.DimensionChunks(world.DimensionNether)
	endCache := srv1.DimensionChunks(world.DimensionEnd)

	owCache.SetBlock(fx, fy, fz, furnaceState)
	netherCache.SetBlock(fx, fy, fz, blastState)
	endCache.SetBlock(fx, fy, fz, smokerState)

	srv1.SetFurnaceStateInDim(world.DimensionOverworld, world.FurnaceBlockEntity{
		ID: "minecraft:furnace",
		X:  fx, Y: fy, Z: fz,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:raw_iron", 4),
			world.NewNamedItemStack("minecraft:coal", 4),
			{},
		},
	})
	srv1.SetFurnaceStateInDim(world.DimensionNether, world.FurnaceBlockEntity{
		ID: "minecraft:blast_furnace",
		X:  fx, Y: fy, Z: fz,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:raw_gold", 4),
			world.NewNamedItemStack("minecraft:coal", 4),
			{},
		},
	})
	srv1.SetFurnaceStateInDim(world.DimensionEnd, world.FurnaceBlockEntity{
		ID: "minecraft:smoker",
		X:  fx, Y: fy, Z: fz,
		Items: [world.FurnaceSlotCount]world.ItemStack{
			world.NewNamedItemStack("minecraft:beef", 4),
			world.NewNamedItemStack("minecraft:coal", 4),
			{},
		},
	})

	// Tick 1: all three furnaces ignite in their own dimensions without colliding.
	if changed := srv1.TickFurnaces(); changed != 3 {
		t.Fatalf("TickFurnaces() changed = %d, want 3 (Overworld+Nether+End)", changed)
	}
	if !world.FurnaceStateLit(owCache.GetBlock(fx, fy, fz)) {
		t.Fatalf("expected Overworld furnace block state to be lit=true")
	}
	if !world.FurnaceStateLit(netherCache.GetBlock(fx, fy, fz)) {
		t.Fatalf("expected Nether blast_furnace block state to be lit=true")
	}
	if !world.FurnaceStateLit(endCache.GetBlock(fx, fy, fz)) {
		t.Fatalf("expected End smoker block state to be lit=true")
	}

	// Tick 100 more ticks: Nether blast_furnace (100t) & End smoker (100t) finish 1 item;
	// Overworld furnace (200t) is mid-smelt!
	for i := 0; i < 100; i++ {
		srv1.TickFurnaces()
	}
	owSnap, ok := srv1.FurnaceAtInDim(world.DimensionOverworld, fx, fy, fz)
	if !ok || owSnap.ID != "minecraft:furnace" || !owSnap.Items[world.FurnaceSlotOutput].IsEmpty() || owSnap.CookingTimer != 101 {
		t.Fatalf("Overworld mid-smelt state unexpected: ok=%v snap=%+v", ok, owSnap)
	}
	netherSnap, ok := srv1.FurnaceAtInDim(world.DimensionNether, fx, fy, fz)
	if !ok || netherSnap.ID != "minecraft:blast_furnace" || netherSnap.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:gold_ingot" {
		t.Fatalf("Nether blast_furnace output unexpected: ok=%v snap=%+v", ok, netherSnap)
	}
	endSnap, ok := srv1.FurnaceAtInDim(world.DimensionEnd, fx, fy, fz)
	if !ok || endSnap.ID != "minecraft:smoker" || endSnap.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:cooked_beef" {
		t.Fatalf("End smoker output unexpected: ok=%v snap=%+v", ok, endSnap)
	}

	// Verify player UI in Nether opens the Nether blast_furnace, not the Overworld furnace.
	netherPlayer, err := srv1.RegisterPlayer(Profile{UUID: OfflineUUID("NetherSmelter"), Name: "NetherSmelter"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv1.SetPlayerDimension(netherPlayer, world.DimensionNether)
	opened, cid, err := srv1.InteractBlockWithHand(netherPlayer, world.DimensionNether, fx, fy, fz, 0, int(HandMain))
	if !opened || err != nil || cid <= 0 {
		t.Fatalf("InteractBlockWithHand in Nether failed: opened=%v cid=%d err=%v", opened, cid, err)
	}
	if _, openKey, ok := openFurnaceForSession(netherPlayer); !ok || openKey.dim != world.DimensionNether {
		t.Fatalf("openFurnaceForSession = (%+v, ok=%v), want Nether", openKey, ok)
	}
	_ = srv1.CloseContainer(netherPlayer, cid, false)

	// SaveAll and restart into srv2; verify all three dimensions' furnaces survive cleanly!
	if err := srv1.SaveAll(); err != nil {
		t.Fatalf("srv1.SaveAll: %v", err)
	}
	srv1.Close()
	_ = store1.Close()
	assertNoLeftoverTmpFilesUnder(t, worldDir)

	srv2, store2 := newPersistentFlatTestServer(t, worldDir)
	defer func() {
		srv2.Close()
		_ = store2.Close()
	}()

	owReload, ok := srv2.FurnaceAtInDim(world.DimensionOverworld, fx, fy, fz)
	if !ok || owReload.ID != "minecraft:furnace" || owReload.Items[world.FurnaceSlotInput].ResolvedID() != "minecraft:raw_iron" || owReload.CookingTimer != 101 {
		t.Fatalf("reloaded Overworld furnace mismatch: ok=%v snap=%+v", ok, owReload)
	}
	netherReload, ok := srv2.FurnaceAtInDim(world.DimensionNether, fx, fy, fz)
	if !ok || netherReload.ID != "minecraft:blast_furnace" || netherReload.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:gold_ingot" {
		t.Fatalf("reloaded Nether blast_furnace mismatch: ok=%v snap=%+v", ok, netherReload)
	}
	endReload, ok := srv2.FurnaceAtInDim(world.DimensionEnd, fx, fy, fz)
	if !ok || endReload.ID != "minecraft:smoker" || endReload.Items[world.FurnaceSlotOutput].ResolvedID() != "minecraft:cooked_beef" {
		t.Fatalf("reloaded End smoker mismatch: ok=%v snap=%+v", ok, endReload)
	}

	// Verify breaking the End smoker drops its items in the End and leaves Overworld & Nether untouched!
	srv2.DropFurnaceContentsInDim(world.DimensionEnd, fx, fy, fz)
	endDroppedBeef := false
	for _, e := range srv2.Entities().AppendAll(nil) {
		if e.IsItem() && e.EffectiveDimension() == world.DimensionEnd && e.Item.ResolvedID() == "minecraft:cooked_beef" {
			endDroppedBeef = true
		}
	}
	if !endDroppedBeef {
		t.Fatalf("expected End smoker drop to spawn cooked_beef item entity in minecraft:the_end")
	}
	if slots := srv2.FurnaceSlotsInDim(world.DimensionOverworld, fx, fy, fz); slots[world.FurnaceSlotInput].ResolvedID() != "minecraft:raw_iron" {
		t.Fatalf("Overworld furnace was corrupted when End furnace broke: %+v", slots)
	}
	if slots := srv2.FurnaceSlotsInDim(world.DimensionNether, fx, fy, fz); slots[world.FurnaceSlotOutput].ResolvedID() != "minecraft:gold_ingot" {
		t.Fatalf("Nether blast_furnace was corrupted when End furnace broke: %+v", slots)
	}

	// Verify explosion in Nether drops Nether blast_furnace contents in the Nether and leaves Overworld untouched!
	srv2.DetonateExplosion(ExplosionOptions{
		Dimension:   world.DimensionNether,
		X:           float64(fx) + 0.5,
		Y:           float64(fy) + 0.5,
		Z:           float64(fz) + 0.5,
		Radius:      4.0,
		Category:    ExplosionSourceTNT,
		DamageCause: "explosion",
	})
	netherDroppedGold := false
	for _, e := range srv2.Entities().AppendAll(nil) {
		if e.IsItem() && e.EffectiveDimension() == world.DimensionNether && e.Item.ResolvedID() == "minecraft:gold_ingot" {
			netherDroppedGold = true
		}
	}
	if !netherDroppedGold {
		t.Fatalf("expected Nether explosion to drop gold_ingot from Nether blast_furnace in minecraft:the_nether")
	}
	if slots := srv2.FurnaceSlotsInDim(world.DimensionOverworld, fx, fy, fz); slots[world.FurnaceSlotInput].ResolvedID() != "minecraft:raw_iron" {
		t.Fatalf("Overworld furnace was corrupted when Nether furnace exploded: %+v", slots)
	}
}
