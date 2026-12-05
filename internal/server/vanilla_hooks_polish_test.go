package server

import (
	"math"
	"math/rand"
	"testing"

	"regionio/internal/registry"
	"regionio/internal/world"
)

func TestVanillaHooksFallingAnvilLandingEndToEnd(t *testing.T) {
	srv := newSurvivalTestServer(t)
	cache := srv.DimensionChunks(world.DimensionOverworld)
	y := world.FlatSurfaceY + 1

	// Spawn a player wearing an iron helmet at (15.5, y, 15.5) and a zombie at (15.5, y, 15.5).
	player, err := srv.RegisterPlayer(Profile{Name: "AnvilVictim", UUID: OfflineUUID("AnvilVictim")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(player)
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 15.5, float64(y), 15.5, 0, 0, true)
	player.SetInventorySlot(ArmorSlotHead, world.NewNamedItemStack("minecraft:iron_helmet", 1))
	SetSlotItemMeta(player, ArmorSlotHead, ItemMeta{})

	zombieID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        15.5,
		Y:        float64(y),
		Z:        15.5,
		OnGround: true,
	})
	srv.SetMobHealth(zombieID, 30.0)

	// Place anvil 6 blocks above the floor so it falls onto the player and zombie via TickDimensionBlockUpdates.
	anvilState := AnvilBlockState("minecraft:anvil", "north")
	_, _ = cache.ApplyBlockWithUpdates(15, y+6, 15, anvilState)

	hpBeforePlayer := player.Snapshot().Health
	hpBeforeZombie := srv.MobHealth(zombieID)

	landed := false
	for tick := 0; tick < 80; tick++ {
		res := srv.TickDimensionBlockUpdates(world.DimensionOverworld)
		if len(res.Landings) > 0 {
			landed = true
			break
		}
	}
	if !landed {
		t.Fatal("expected falling anvil to land within 80 ticks")
	}

	if gotZ := srv.MobHealth(zombieID); gotZ >= hpBeforeZombie {
		t.Fatalf("expected falling anvil to damage zombie: before=%.1f after=%.1f", hpBeforeZombie, gotZ)
	}
	if gotP := player.Snapshot().Health; gotP >= hpBeforePlayer {
		t.Fatalf("expected falling anvil to damage player: before=%.1f after=%.1f", hpBeforePlayer, gotP)
	}
	if helmetMeta := GetSlotItemMeta(player, ArmorSlotHead); helmetMeta.Damage <= 0 {
		t.Fatalf("expected falling anvil to wear player helmet durability, got Damage=%d", helmetMeta.Damage)
	}
}

func TestVanillaHooksWaterSplashHitEnderman(t *testing.T) {
	srv := newSurvivalTestServer(t)
	y := world.FlatSurfaceY + 1

	endermanID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeEnderman),
		TypeName: MobTypeEnderman,
		X:        20.5,
		Y:        float64(y),
		Z:        20.5,
		OnGround: true,
	})
	srv.SetMobHealth(endermanID, 40.0)

	affected := srv.ApplySplashPotionAt(world.DimensionOverworld, 20.5, float64(y), 20.5, PotionWater, 0)
	if affected < 1 {
		t.Fatalf("ApplySplashPotionAt(water) affected = %d, want >= 1", affected)
	}
	if hp := srv.MobHealth(endermanID); hp != 39.0 {
		t.Fatalf("Enderman HP after water splash = %.1f, want 39.0", hp)
	}
	ent := srv.Entities().Get(endermanID)
	if ent == nil {
		t.Fatal("expected Enderman to survive 1.0 water damage")
	}
	if math.Hypot(ent.X-20.5, ent.Z-20.5) < 0.5 && math.Abs(ent.Y-float64(y)) < 0.5 {
		t.Fatalf("expected Enderman to teleport away on water splash, stayed at (%.2f, %.2f, %.2f)", ent.X, ent.Y, ent.Z)
	}
}

func TestVanillaHooksWolfHitByLlamaSpit(t *testing.T) {
	srv := newSurvivalTestServer(t)
	y := world.FlatSurfaceY + 1

	llamaID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeLlama),
		TypeName: MobTypeLlama,
		X:        10.5,
		Y:        float64(y),
		Z:        10.5,
		OnGround: true,
	})
	wolfID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeWolf),
		TypeName: MobTypeWolf,
		X:        13.5,
		Y:        float64(y),
		Z:        10.5,
		OnGround: true,
	})
	srv.SetMobHealth(wolfID, 8.0)

	// Make wild wolf angry at the llama before the spit lands.
	if st := srv.ensureTamedMobState(wolfID, MobTypeWolf); st != nil {
		mgr := srv.tamedManager()
		mgr.mu.Lock()
		st.TargetEntityID = llamaID
		st.AngerTicks = 400
		mgr.mu.Unlock()
	}

	spitID, err := srv.SpawnLlamaSpit(world.DimensionOverworld, llamaID, 12.6, float64(y)+0.7, 10.5, 0.9, 0.0, 0.0)
	if err != nil || spitID <= 0 {
		t.Fatalf("SpawnLlamaSpit: id=%d err=%v", spitID, err)
	}
	srv.TickLlamaSpits()

	wolf := srv.Entities().Get(wolfID)
	if wolf == nil {
		t.Fatal("expected wolf to survive 1.0 llama_spit damage")
	}
	if srv.MobHealth(wolfID) != 7.0 {
		t.Fatalf("wolf HP after llama_spit = %.1f, want 7.0", srv.MobHealth(wolfID))
	}
	if wolf.X <= 13.5 {
		t.Fatalf("expected wild wolf to flee +X away from llama, got X=%.2f", wolf.X)
	}
	if st, ok := srv.GetTamedMobState(wolfID); !ok || st.TargetEntityID != 0 || st.AngerTicks != 0 {
		t.Fatalf("expected wolf target/anger cleared after llama_spit, got ok=%v st=%+v", ok, st)
	}
}

func TestVanillaHooksBurningProjectileExtinguishInPowderSnow(t *testing.T) {
	srv := newSurvivalTestServer(t)
	cache := srv.DimensionChunks(world.DimensionOverworld)
	y := world.FlatSurfaceY + 1

	powderSnow, ok := world.BlockStateByName("minecraft:powder_snow", nil)
	if !ok {
		t.Fatal("missing minecraft:powder_snow block state")
	}

	// 1. Player Flame bow arrow melts powder_snow and is extinguished before hitting zombie behind it.
	cache.SetBlock(8, y+1, 11, powderSnow)

	archer, err := srv.RegisterPlayer(Profile{Name: "FlameArcher", UUID: OfflineUUID("FlameArcher")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(archer)
	_ = srv.SetPlayerGameMode(archer, GameModeSurvival)
	srv.SetPlayerTransform(archer, 8.5, float64(y), 8.5, 0, 0, true) // Looking +Z

	bowSlot := world.HotbarContainerOffset
	arrowSlot := world.HotbarContainerOffset + 1
	archer.SetInventorySlot(bowSlot, world.NewNamedItemStack(BowItemID, 1))
	archer.SetInventorySlot(arrowSlot, world.NewNamedItemStack("minecraft:arrow", 4))
	archer.SetSelectedSlot(0)
	SetSlotItemMeta(archer, bowSlot, ItemMeta{
		Enchantments: map[string]int{"minecraft:flame": 1},
	})

	zombieID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        8.5,
		Y:        float64(y),
		Z:        14.5,
		OnGround: true,
	})
	srv.SetMobHealth(zombieID, 40.0)

	srv.StartDrawingRangedWeapon(archer, HandMain)
	srv.SetWeaponDrawTicks(archer, 20)
	if !srv.ReleaseProjectileWeapon(archer) {
		t.Fatal("expected Flame bow release to fire arrow")
	}
	if got := cache.GetBlock(8, y+1, 11); got != world.StateAir {
		t.Fatalf("expected burning arrow to melt powder_snow to air, got %s", world.BlockName(got))
	}
	if srv.IsEntityOnFire(zombieID) {
		t.Fatal("expected arrow extinguished by powder_snow NOT to ignite zombie behind it")
	}

	// 2. Burning world projectile via OnProjectileBlockImpact melts powder_snow and extinguishes.
	cache.SetBlock(20, y+1, 20, powderSnow)
	arrowID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex("minecraft:arrow"),
		TypeName: "minecraft:arrow",
		X:        20.5,
		Y:        float64(y) + 1.5,
		Z:        20.5,
	})
	srv.SetEntityFireTicks(arrowID, 100)
	_, _ = srv.OnProjectileBlockImpact(world.DimensionOverworld, 20, y+1, 20, 19.5, float64(y)+1.5, 20.5, 20.5, float64(y)+1.5, 20.5, arrowID, "minecraft:arrow")
	if got := cache.GetBlock(20, y+1, 20); got != world.StateAir {
		t.Fatalf("expected burning projectile impact to melt powder_snow to air, got %s", world.BlockName(got))
	}
	if srv.IsEntityOnFire(arrowID) {
		t.Fatal("expected burning projectile to be extinguished after passing through powder_snow")
	}
}

func TestVanillaHooksWitchDamagedBySourceAndMagicResistance(t *testing.T) {
	srv := newSurvivalTestServer(t)
	y := world.FlatSurfaceY + 1

	witchID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeWitch),
		TypeName: MobTypeWitch,
		X:        30.5,
		Y:        float64(y),
		Z:        30.5,
		OnGround: true,
	})
	srv.SetMobHealth(witchID, 26.0)

	// 1. Self-magic damage is fully absorbed (0 dealt).
	if dealt, killed := srv.DamageMobWithSource(witchID, 10.0, "indirect_magic", witchID); dealt != 0 || killed {
		t.Fatalf("self-magic damage on Witch = (%.2f, %v), want (0, false)", dealt, killed)
	}

	// 2. External magic damage is reduced by 85% (20.0 * 0.15 = 3.0).
	dealt, killed := srv.DamageMobWithSource(witchID, 20.0, "magic", 999)
	if killed || math.Abs(float64(dealt-3.0)) > 1e-4 {
		t.Fatalf("magic damage on Witch = (%.2f, %v), want (3.0, false)", dealt, killed)
	}
	if hp := srv.MobHealth(witchID); math.Abs(float64(hp-23.0)) > 1e-4 {
		t.Fatalf("Witch HP after 20 magic damage = %.2f, want 23.0", hp)
	}

	// 3. Fire source damage ("hot_floor") records LastDamageWasFire via OnWitchDamagedBySource2612
	// so StepWitch2612 drinks a Fire Resistance potion even when not burning.
	gt, dt := srv.WorldTime()
	srv.SetWorldTime(gt+20, dt+20)
	if _, killed := srv.DamageMobWithSource(witchID, 2.0, "hot_floor", 0); killed {
		t.Fatal("expected Witch to survive 2.0 hot_floor damage")
	}
	mgr := srv.illagerManager()
	mgr.mu.RLock()
	st := mgr.witches[witchID]
	lastWasFire := st != nil && st.LastDamageWasFire
	mgr.mu.RUnlock()
	if !lastWasFire {
		t.Fatal("expected OnWitchDamagedBySource2612 to record LastDamageWasFire=true on hot_floor damage")
	}
	rng := rand.New(rand.NewSource(1))
	drankFireRes := false
	for i := 0; i < 40; i++ {
		srv.TickIllagersWitchesRavagersAndVexes(rng)
		if ws, ok := srv.GetWitchState(witchID); ok && ws.Drinking && ws.DrinkingPotion == WitchPotionFireResistance {
			drankFireRes = true
			break
		}
	}
	if !drankFireRes {
		t.Fatalf("expected Witch to drink %s after hot_floor damage", WitchPotionFireResistance)
	}

	// 4. Subsequent non-fire damage clears LastDamageWasFire.
	gt, dt = srv.WorldTime()
	srv.SetWorldTime(gt+20, dt+20)
	_, _ = srv.DamageMobWithSource(witchID, 1.0, "player_attack", 999)
	mgr.mu.RLock()
	lastWasFireAfter := mgr.witches[witchID] != nil && mgr.witches[witchID].LastDamageWasFire
	mgr.mu.RUnlock()
	if lastWasFireAfter {
		t.Fatal("expected non-fire damage to clear Witch LastDamageWasFire")
	}
}
