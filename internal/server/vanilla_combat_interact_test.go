package server

import (
	"math"
	"math/rand"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

func TestVanillaCombatDimensionScopedNetherAndEnd(t *testing.T) {
	srv := newSurvivalTestServer(t)
	owCol := &survivalPacketCollector{}
	netherCol := &survivalPacketCollector{}
	endCol := &survivalPacketCollector{}

	owPlayer, err := srv.RegisterPlayer(Profile{Name: "OWWatcher", UUID: OfflineUUID("OWWatcher")}, owCol.send)
	if err != nil {
		t.Fatalf("RegisterPlayer(OW): %v", err)
	}
	netherPlayer, err := srv.RegisterPlayer(Profile{Name: "NetherFighter", UUID: OfflineUUID("NetherFighter")}, netherCol.send)
	if err != nil {
		t.Fatalf("RegisterPlayer(Nether): %v", err)
	}
	endPlayer, err := srv.RegisterPlayer(Profile{Name: "EndFighter", UUID: OfflineUUID("EndFighter")}, endCol.send)
	if err != nil {
		t.Fatalf("RegisterPlayer(End): %v", err)
	}

	_ = srv.SetPlayerGameMode(owPlayer, GameModeSurvival)
	_ = srv.SetPlayerGameMode(netherPlayer, GameModeSurvival)
	_ = srv.SetPlayerGameMode(endPlayer, GameModeSurvival)

	feetY := float64(world.FlatSurfaceY + 1)
	owPlayer.SetDimension(world.DimensionOverworld)
	srv.SetPlayerTransform(owPlayer, 8.5, feetY, 8.5, 0, 0, true)

	netherPlayer.SetDimension(world.DimensionNether)
	srv.SetPlayerTransform(netherPlayer, 8.5, feetY, 8.5, 0, 0, true)
	netherPlayer.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	netherPlayer.SetSelectedSlot(0)

	endPlayer.SetDimension(world.DimensionEnd)
	srv.SetPlayerTransform(endPlayer, 8.5, feetY, 8.5, 0, 0, true)
	endPlayer.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	endPlayer.SetSelectedSlot(0)

	// Build a solid wall in the Nether at Z=11 (feetY and feetY+1) while Overworld is open air,
	// so knockback in the Nether must check DimensionChunks(Nether) and stop at the Nether wall.
	stoneState, ok := world.DefaultBlockStateID("minecraft:netherrack")
	if !ok || stoneState == 0 {
		stoneState = 1
	}
	netherChunks := srv.DimensionChunks(world.DimensionNether)
	for x := 6; x <= 10; x++ {
		for z := 6; z <= 14; z++ {
			netherChunks.SetBlock(x, int(feetY)-1, z, stoneState)
		}
		netherChunks.SetBlock(x, int(feetY), 11, stoneState)
		netherChunks.SetBlock(x, int(feetY)+1, 11, stoneState)
	}

	netherZombieID := srv.Entities().Add(&world.Entity{
		TypeID:    registry.EntityTypeIndex(MobTypeZombie),
		TypeName:  MobTypeZombie,
		Dimension: world.DimensionNether,
		X:         8.5,
		Y:         feetY,
		Z:         10.7, // right in front of the Nether wall at Z=11
		OnGround:  true,
	})
	srv.SetMobHealth(netherZombieID, 20.0)

	// Cross-dimension attack from Overworld player against Nether zombie must be rejected.
	if dealt, killed := srv.AttackEntity(owPlayer, netherZombieID); dealt != 0 || killed {
		t.Fatalf("cross-dimension attack from Overworld hit Nether zombie: dealt=%v killed=%v", dealt, killed)
	}

	owCol.reset()
	netherCol.reset()
	endCol.reset()

	netherPlayer.SetAttackStrengthTicks(30)
	dealt, killed := srv.AttackEntity(netherPlayer, netherZombieID)
	if dealt <= 0 || killed {
		t.Fatalf("Nether hit 1 = (%v, %v), want (>0, false)", dealt, killed)
	}
	if netherCol.count(protocol.PlayHurtAnimation) == 0 || netherCol.count(protocol.PlayDamageEvent) == 0 ||
		netherCol.count(protocol.PlaySetEntityMotion) == 0 || netherCol.count(PlaySoundPacketID) == 0 {
		t.Fatalf("Nether player missing combat packets: hurt=%d dmg=%d motion=%d sound=%d",
			netherCol.count(protocol.PlayHurtAnimation), netherCol.count(protocol.PlayDamageEvent),
			netherCol.count(protocol.PlaySetEntityMotion), netherCol.count(PlaySoundPacketID))
	}
	if owCol.count(protocol.PlayHurtAnimation) != 0 || owCol.count(protocol.PlayDamageEvent) != 0 ||
		owCol.count(protocol.PlaySetEntityMotion) != 0 || owCol.count(PlaySoundPacketID) != 0 {
		t.Fatalf("Overworld player leaked Nether combat packets: hurt=%d dmg=%d motion=%d sound=%d",
			owCol.count(protocol.PlayHurtAnimation), owCol.count(protocol.PlayDamageEvent),
			owCol.count(protocol.PlaySetEntityMotion), owCol.count(PlaySoundPacketID))
	}
	if endCol.count(protocol.PlayHurtAnimation) != 0 {
		t.Fatalf("End player leaked Nether hurt packet")
	}
	// Verify Nether knockback respected the Nether wall at Z=11 (did not push into Z >= 11).
	nzEnt := srv.Entities().Get(netherZombieID)
	if nzEnt == nil || nzEnt.Z >= 11.0 {
		t.Fatalf("Nether zombie pushed through Nether wall: ent=%+v", nzEnt)
	}

	// Kill the Nether zombie and confirm death + remove packets only go to Nether player.
	owCol.reset()
	netherCol.reset()
	srv.SetMobHealth(netherZombieID, 1.0)
	netherPlayer.SetAttackStrengthTicks(30)
	_, killed = srv.AttackEntity(netherPlayer, netherZombieID)
	if !killed {
		t.Fatal("expected Nether zombie to die")
	}
	if netherCol.count(protocol.PlayEntityEvent) == 0 || netherCol.count(protocol.PlayRemoveEntities) == 0 {
		t.Fatalf("Nether player missing death/remove packets: event=%d remove=%d",
			netherCol.count(protocol.PlayEntityEvent), netherCol.count(protocol.PlayRemoveEntities))
	}
	if owCol.count(protocol.PlayEntityEvent) != 0 || owCol.count(protocol.PlayRemoveEntities) != 0 {
		t.Fatalf("Overworld player leaked Nether death/remove packets: event=%d remove=%d",
			owCol.count(protocol.PlayEntityEvent), owCol.count(protocol.PlayRemoveEntities))
	}

	// End dimension combat broadcasts only to End player.
	endMobID := srv.Entities().Add(&world.Entity{
		TypeID:    registry.EntityTypeIndex(MobTypeEnderman),
		TypeName:  MobTypeEnderman,
		Dimension: world.DimensionEnd,
		X:         8.5,
		Y:         feetY,
		Z:         10.0,
		OnGround:  true,
	})
	srv.SetMobHealth(endMobID, 2.0)
	owCol.reset()
	netherCol.reset()
	endCol.reset()
	endPlayer.SetAttackStrengthTicks(30)
	if _, killedEnd := srv.AttackEntity(endPlayer, endMobID); !killedEnd {
		t.Fatal("expected Enderman in The End to die")
	}
	if endCol.count(protocol.PlayEntityEvent) == 0 || endCol.count(protocol.PlayRemoveEntities) == 0 {
		t.Fatalf("End player missing End death/remove packets")
	}
	if owCol.count(protocol.PlayEntityEvent) != 0 || netherCol.count(protocol.PlayEntityEvent) != 0 {
		t.Fatalf("End combat packets leaked to Overworld/Nether")
	}
}

func TestVanillaCombatUnifiedSharpnessSmiteBoAAndSingleXP(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	player, err := srv.RegisterPlayer(Profile{Name: "EnchKnight", UUID: OfflineUUID("EnchKnight")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(player, 8.5, feetY, 8.5, 0, 0, true)

	slot := world.HotbarContainerOffset
	player.SetSelectedSlot(0)

	// 1. Exact 1x XP on Sharpness V kill (no double XP!).
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	var sharpMeta ItemMeta
	sharpMeta.SetEnchantment("minecraft:sharpness", 5) // +3.0 -> 10.0 total
	SetSlotItemMeta(player, slot, sharpMeta)

	zombieID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(zombieID, 9.0) // base 7.0 alone would NOT kill; Sharpness V (10.0) kills!
	col.reset()
	player.SetAttackStrengthTicks(30)
	dealt, killed := srv.AttackEntityWithEnchantments(player, zombieID)
	if !killed || math.Abs(float64(dealt-10.0)) > 1e-4 {
		t.Fatalf("Sharpness V kill: dealt=%v killed=%v, want (10.0, true)", dealt, killed)
	}
	var totalXP int32
	for _, ent := range srv.Entities().All() {
		if ent.IsExperienceOrb() {
			cnt := srv.ExperienceOrbCount(ent.ID)
			if cnt < 1 {
				cnt = 1
			}
			totalXP += srv.ExperienceOrbValue(ent.ID) * cnt
		}
	}
	if totalXP != 5 {
		t.Fatalf("total XP orbs spawned for 1 Zombie kill = %d, want exact 1x = 5 (no double XP)", totalXP)
	}
	if col.count(PlayAnimateCB) == 0 {
		t.Fatal("expected AnimateMagicCriticalHit packet on Sharpness hit")
	}

	// 2. Sharpness bonus finishing a Large Slime triggers full death pipeline -> Slime splits!
	slimeID, err := srv.SpawnSlime(world.DimensionOverworld, 8.5, feetY, 10.0, 4)
	if err != nil {
		t.Fatalf("SpawnSlime: %v", err)
	}
	srv.SetMobHealth(slimeID, 9.0) // base 7.0 would leave 2 HP; Sharpness V (10.0) finishes it!
	player.SetAttackStrengthTicks(30)
	_, killedSlime := srv.AttackEntityWithEnchantments(player, slimeID)
	if !killedSlime {
		t.Fatal("expected Sharpness V sword to finish 9 HP Slime")
	}
	childSlimes := 0
	for _, ent := range srv.Entities().All() {
		if canonicalResourceName(ent.TypeName) == MobTypeSlime && ent.ID != slimeID {
			childSlimes++
		}
	}
	if childSlimes < 2 {
		t.Fatalf("Sharpness-killed large Slime split into %d child slimes, want >= 2", childSlimes)
	}

	// 3. Smite V (+12.5 vs undead, +0 vs non-undead).
	var smiteMeta ItemMeta
	smiteMeta.SetEnchantment("minecraft:smite", 5)
	SetSlotItemMeta(player, slot, smiteMeta)

	undeadID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(undeadID, 30.0)
	player.SetAttackStrengthTicks(30)
	smiteDealt, _ := srv.AttackEntityWithEnchantments(player, undeadID)
	if math.Abs(float64(smiteDealt-19.5)) > 1e-4 {
		t.Fatalf("Smite V vs Zombie dealt %v, want 19.5 (7.0 + 12.5)", smiteDealt)
	}
	srv.Entities().Remove(undeadID)

	pigID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypePig),
		TypeName: MobTypePig,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(pigID, 20.0)
	player.SetAttackStrengthTicks(30)
	smitePig, _ := srv.AttackEntityWithEnchantments(player, pigID)
	if math.Abs(float64(smitePig-7.0)) > 1e-4 {
		t.Fatalf("Smite V vs Pig dealt %v, want 7.0", smitePig)
	}
	srv.Entities().Remove(pigID)

	// 4. Bane of Arthropods V (+12.5 vs Spider + Slowness IV).
	var boaMeta ItemMeta
	boaMeta.SetEnchantment("minecraft:bane_of_arthropods", 5)
	SetSlotItemMeta(player, slot, boaMeta)

	spiderID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeSpider),
		TypeName: MobTypeSpider,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(spiderID, 40.0)
	player.SetAttackStrengthTicks(30)
	boaDealt, _ := srv.AttackEntityWithEnchantments(player, spiderID)
	if math.Abs(float64(boaDealt-19.5)) > 1e-4 {
		t.Fatalf("Bane of Arthropods V vs Spider dealt %v, want 19.5", boaDealt)
	}
	if !srv.HasEntityEffect(spiderID, EffectSlowness) {
		t.Fatal("expected Bane of Arthropods to apply Slowness IV to Spider")
	}
	srv.Entities().Remove(spiderID)

	// 5. Mob hurt invulnerability frames (10 ticks when world clock is active).
	SetSlotItemMeta(player, slot, ItemMeta{})
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:wooden_sword", 1)) // 4.0 dmg
	srv.SetWorldTime(100, 100)
	iframeMob := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(iframeMob, 20.0)

	player.SetAttackStrengthTicks(30)
	if d1, _ := srv.AttackEntity(player, iframeMob); math.Abs(float64(d1-4.0)) > 1e-4 {
		t.Fatalf("first hit dmg = %v, want 4.0", d1)
	}
	// Same tick rapid hit (<= 4.0) must be blocked by 10-tick i-frames.
	player.SetAttackStrengthTicks(30)
	if d2, _ := srv.AttackEntity(player, iframeMob); d2 != 0 {
		t.Fatalf("same-tick rapid hit dmg = %v, want 0 (blocked by mob i-frames)", d2)
	}
	// Stronger hit within i-frame window (7.0 > 4.0) deals only delta 3.0.
	srv.SetWorldTime(105, 105)
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	player.SetAttackStrengthTicks(30)
	if d3, _ := srv.AttackEntity(player, iframeMob); math.Abs(float64(d3-3.0)) > 1e-4 {
		t.Fatalf("stronger hit within i-frame window dealt %v, want delta 3.0", d3)
	}
	// After 10 ticks (tick 110), full 7.0 damage lands again.
	srv.SetWorldTime(110, 110)
	player.SetAttackStrengthTicks(30)
	if d4, _ := srv.AttackEntity(player, iframeMob); math.Abs(float64(d4-7.0)) > 1e-4 {
		t.Fatalf("post-iframe hit dmg = %v, want 7.0", d4)
	}
	if hp := srv.MobHealth(iframeMob); math.Abs(float64(hp-6.0)) > 1e-4 {
		t.Fatalf("mob HP after i-frame sequence = %v, want 6.0 (20 - 4 - 3 - 7)", hp)
	}
}

func TestVanillaCombatKnockbackFireAspectLootingAndCamelKilled(t *testing.T) {
	srv := newSurvivalTestServer(t)
	player, err := srv.RegisterPlayer(Profile{Name: "EnchHero", UUID: OfflineUUID("EnchHero")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(player, 8.5, feetY, 8.5, 0, 0, true)
	slot := world.HotbarContainerOffset
	player.SetSelectedSlot(0)

	// 1. Knockback II increases velocity impulse significantly over unenchanted sword.
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:wooden_sword", 1))
	SetSlotItemMeta(player, slot, ItemMeta{})
	pigPlain := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypePig),
		TypeName: MobTypePig,
		X:        8.5,
		Y:        feetY,
		Z:        10.5,
		OnGround: true,
	})
	player.SetAttackStrengthTicks(30)
	srv.AttackEntity(player, pigPlain)
	plainVelZ := srv.Entities().Get(pigPlain).VelocityZ
	srv.Entities().Remove(pigPlain)

	var kbMeta ItemMeta
	kbMeta.SetEnchantment("minecraft:knockback", 2) // +1.0 strength
	SetSlotItemMeta(player, slot, kbMeta)
	pigKB := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypePig),
		TypeName: MobTypePig,
		X:        8.5,
		Y:        feetY,
		Z:        10.5,
		OnGround: true,
	})
	player.SetAttackStrengthTicks(30)
	srv.AttackEntity(player, pigKB)
	kbVelZ := srv.Entities().Get(pigKB).VelocityZ
	if kbVelZ <= plainVelZ*2 {
		t.Fatalf("Knockback II VelocityZ=%d, want > 2x plain VelocityZ=%d", kbVelZ, plainVelZ)
	}
	srv.Entities().Remove(pigKB)

	// 2. Fire Aspect II ignites living mobs (160 ticks) and cooks meat/fish drops on kill.
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	var faMeta ItemMeta
	faMeta.SetEnchantment("minecraft:fire_aspect", 2)
	SetSlotItemMeta(player, slot, faMeta)

	cowBurn := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeCow),
		TypeName: MobTypeCow,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(cowBurn, 20.0)
	player.SetAttackStrengthTicks(30)
	srv.AttackEntity(player, cowBurn)
	if !srv.IsEntityOnFire(cowBurn) || srv.EntityFireTicks(cowBurn) != 160 {
		t.Fatalf("Fire Aspect II cow fire ticks = %d (onFire=%v), want 160/true", srv.EntityFireTicks(cowBurn), srv.IsEntityOnFire(cowBurn))
	}
	srv.Entities().Remove(cowBurn)

	// Fire-immune Blaze must NOT ignite from Fire Aspect.
	blazeID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeBlaze),
		TypeName: MobTypeBlaze,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(blazeID, 30.0)
	player.SetAttackStrengthTicks(30)
	srv.AttackEntity(player, blazeID)
	if srv.IsEntityOnFire(blazeID) {
		t.Fatal("fire-immune Blaze should not be ignited by Fire Aspect")
	}
	srv.Entities().Remove(blazeID)

	// One-shotting cookable mobs with Fire Aspect yields cooked drops.
	cookCases := []struct {
		mobType    string
		wantCooked string
	}{
		{MobTypeCow, "minecraft:cooked_beef"},
		{MobTypePig, "minecraft:cooked_porkchop"},
		{MobTypeSheep, "minecraft:cooked_mutton"},
		{MobTypeChicken, "minecraft:cooked_chicken"},
		{MobTypeRabbit, "minecraft:cooked_rabbit"},
		{MobTypeCod, "minecraft:cooked_cod"},
		{MobTypeSalmon, "minecraft:cooked_salmon"},
	}
	for _, tc := range cookCases {
		foundCooked := false
		for attempt := 0; attempt < 16 && !foundCooked; attempt++ {
			for _, e := range srv.Entities().All() {
				if e.IsItem() {
					srv.Entities().Remove(e.ID)
				}
			}
			mobID := srv.Entities().Add(&world.Entity{
				TypeID:   registry.EntityTypeIndex(tc.mobType),
				TypeName: tc.mobType,
				X:        8.5,
				Y:        feetY,
				Z:        10.0,
				OnGround: true,
			})
			srv.SetMobHealth(mobID, 1.0)
			player.SetAttackStrengthTicks(30)
			_, killed := srv.AttackEntity(player, mobID)
			if !killed {
				t.Fatalf("failed to kill %s with Fire Aspect sword", tc.mobType)
			}
			for _, e := range srv.Entities().All() {
				if e.IsItem() && e.Item.ResolvedID() == tc.wantCooked && e.Item.Count >= 1 {
					foundCooked = true
					break
				}
			}
		}
		if !foundCooked {
			t.Fatalf("Fire Aspect kill of %s did not drop %s", tc.mobType, tc.wantCooked)
		}
	}

	// 3. Looting III increases common drops across general mobs (e.g. Zombie, Pig, Creeper).
	rng0 := rand.New(rand.NewSource(42))
	rng3 := rand.New(rand.NewSource(42))
	var sum0, sum3 int32
	for i := 0; i < 64; i++ {
		for _, d := range MobLootDropsWithOptions(MobTypeZombie, rng0, 0, false) {
			if d.ResolvedID() == "minecraft:rotten_flesh" {
				sum0 += d.Count
			}
		}
		for _, d := range MobLootDropsWithOptions(MobTypeZombie, rng3, 3, false) {
			if d.ResolvedID() == "minecraft:rotten_flesh" {
				sum3 += d.Count
			}
		}
	}
	if sum3 <= sum0 {
		t.Fatalf("Looting III total rotten_flesh (%d) did not exceed Looting 0 (%d)", sum3, sum0)
	}

	// 4. OnCamelKilled drops saddle when a saddled Camel dies via melee combat.
	for _, e := range srv.Entities().All() {
		if e.IsItem() {
			srv.Entities().Remove(e.ID)
		}
	}
	camelID, err := srv.SpawnCamel(world.DimensionOverworld, 8.5, feetY, 10.0, false)
	if err != nil {
		t.Fatalf("SpawnCamel: %v", err)
	}
	if !srv.SetCamelSaddled(camelID, true) {
		t.Fatal("SetCamelSaddled failed")
	}
	srv.SetMobHealth(camelID, 1.0)
	SetSlotItemMeta(player, slot, ItemMeta{})
	player.SetAttackStrengthTicks(30)
	if _, killed := srv.AttackEntityWithEnchantments(player, camelID); !killed {
		t.Fatal("expected Camel to die")
	}
	foundSaddle := false
	for _, e := range srv.Entities().All() {
		if e.IsItem() && e.Item.ResolvedID() == SaddleItemID {
			foundSaddle = true
			break
		}
	}
	if !foundSaddle {
		t.Fatal("expected saddled Camel death to invoke OnCamelKilled and drop minecraft:saddle")
	}
}

func TestVanillaCombatMaceSmashDensityBreachAndWindBurst(t *testing.T) {
	// 1. Unit-check MaceSmashBonusDamage formula (vanilla MC 26.1.2).
	if got := MaceSmashBonusDamage(1.5, 0); got != 0 {
		t.Fatalf("MaceSmashBonusDamage(1.5, 0) = %v, want 0", got)
	}
	if got := MaceSmashBonusDamage(3.0, 0); math.Abs(float64(got-12.0)) > 1e-4 {
		t.Fatalf("MaceSmashBonusDamage(3.0, 0) = %v, want 12.0", got)
	}
	if got := MaceSmashBonusDamage(5.0, 0); math.Abs(float64(got-16.0)) > 1e-4 {
		t.Fatalf("MaceSmashBonusDamage(5.0, 0) = %v, want 16.0", got)
	}
	if got := MaceSmashBonusDamage(10.0, 0); math.Abs(float64(got-24.0)) > 1e-4 {
		t.Fatalf("MaceSmashBonusDamage(10.0, 0) = %v, want 24.0", got)
	}
	if got := MaceSmashBonusDamage(10.0, 5); math.Abs(float64(got-49.0)) > 1e-4 {
		t.Fatalf("MaceSmashBonusDamage(10.0, 5) = %v, want 49.0", got)
	}

	// 2. Unit-check Breach armor penetration formula (-15% armor reduction per level).
	baseAfter := DamageAfterArmorWithBreach(10.0, 20.0, 8.0, 0) // 70% armor -> 3.0
	breach4 := DamageAfterArmorWithBreach(10.0, 20.0, 8.0, 4)   // 70% - 60% = 10% armor -> 9.0
	if math.Abs(float64(baseAfter-3.0)) > 1e-3 || math.Abs(float64(breach4-9.0)) > 1e-3 {
		t.Fatalf("DamageAfterArmorWithBreach: base=%v (want 3.0), breach4=%v (want 9.0)", baseAfter, breach4)
	}

	// 3. End-to-end Mace Smash + Density V + Wind Burst II:
	//    - Deals smash + density bonus damage
	//    - Resets player fallDistance to 0
	//    - Knocks up attacker via PlaySetEntityMotion and radially knocks back nearby mobs
	//    - Broadcasts smash + wind burst sounds and particles
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	player, err := srv.RegisterPlayer(Profile{Name: "MaceLord", UUID: OfflineUUID("MaceLord")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(player, 8.5, feetY+2.0, 8.5, 0, 0, false)
	slot := world.HotbarContainerOffset
	player.SetSelectedSlot(0)
	player.SetInventorySlot(slot, world.NewNamedItemStack("minecraft:mace", 1))
	var maceMeta ItemMeta
	maceMeta.SetEnchantment(EnchantDensity, 5)
	maceMeta.SetEnchantment(EnchantWindBurst, 2)
	SetSlotItemMeta(player, slot, maceMeta)

	targetID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeZombie),
		TypeName: MobTypeZombie,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(targetID, 200.0)
	bystanderID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypePig),
		TypeName: MobTypePig,
		X:        10.0, // 1.5 blocks from target (within 3.5 smash knockback radius)
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	srv.SetMobHealth(bystanderID, 20.0)

	player.SetFallDistance(10.0)
	player.SetAttackStrengthTicks(40)
	col.reset()

	dealt, killed := srv.AttackEntityWithEnchantments(player, targetID)
	// Base 6.0 * 1.5 crit = 9.0 + MaceSmash(10.0, Density 5) = 49.0 -> 58.0 total!
	if killed || math.Abs(float64(dealt-58.0)) > 1e-3 {
		t.Fatalf("Mace Smash (d=10, Density V): dealt=%v killed=%v, want (58.0, false)", dealt, killed)
	}
	if fd := player.FallDistance(); fd != 0 {
		t.Fatalf("player FallDistance after Mace Smash = %v, want 0", fd)
	}
	bystander := srv.Entities().Get(bystanderID)
	if bystander == nil || (bystander.VelocityX == 0 && bystander.VelocityY == 0 && bystander.VelocityZ == 0) {
		t.Fatalf("expected nearby bystander to receive radial Mace smash knockback, got %+v", bystander)
	}
	if col.count(PlayLevelParticlesCB) == 0 || col.count(PlaySoundPacketID) == 0 {
		t.Fatalf("expected smash & wind burst particles/sounds: particles=%d sounds=%d",
			col.count(PlayLevelParticlesCB), col.count(PlaySoundPacketID))
	}
	// Verify Wind Burst sent an upward PlaySetEntityMotion to the attacker.
	foundAttackerKnockup := false
	col.mu.Lock()
	pktsCopy := append([]survivalTestPacket(nil), col.pkts...)
	col.mu.Unlock()
	for _, pkt := range pktsCopy {
		if pkt.id != protocol.PlaySetEntityMotion {
			continue
		}
		r := protocol.NewReader(pkt.body)
		eid, err := r.VarInt()
		if err != nil || eid != player.EntityID {
			continue
		}
		_, vy, _, err := r.LPVec3()
		if err == nil && vy > 0.9 {
			foundAttackerKnockup = true
			break
		}
	}
	if !foundAttackerKnockup {
		t.Fatal("expected Wind Burst II Mace smash to send upward PlaySetEntityMotion to attacker")
	}

	// 4. Breach IV penetrates PvP diamond armor!
	srv.SetPvP(true)
	victim, err := srv.RegisterPlayer(Profile{Name: "ArmoredFoe", UUID: OfflineUUID("ArmoredFoe")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(victim): %v", err)
	}
	_ = srv.SetPlayerGameMode(victim, GameModeSurvival)
	srv.SetPlayerTransform(victim, 8.5, feetY, 10.0, 0, 0, true)
	victim.SetInventorySlot(ArmorSlotHead, world.NewNamedItemStack("minecraft:diamond_helmet", 1))
	victim.SetInventorySlot(ArmorSlotChest, world.NewNamedItemStack("minecraft:diamond_chestplate", 1))
	victim.SetInventorySlot(ArmorSlotLegs, world.NewNamedItemStack("minecraft:diamond_leggings", 1))
	victim.SetInventorySlot(ArmorSlotFeet, world.NewNamedItemStack("minecraft:diamond_boots", 1))

	// Plain mace on ground (no fall) vs full diamond armor.
	srv.SetPlayerTransform(player, 8.5, feetY, 8.5, 0, 0, true)
	player.SetFallDistance(0)
	SetSlotItemMeta(player, slot, ItemMeta{})
	player.SetAttackStrengthTicks(40)
	plainPvP, _ := srv.AttackEntity(player, victim.EntityID)

	// Breach IV mace on ground vs full diamond armor.
	srv.SetPlayerHealth(victim, 20.0, 20, 5.0)
	var breachMeta ItemMeta
	breachMeta.SetEnchantment(EnchantBreach, 4)
	SetSlotItemMeta(player, slot, breachMeta)
	player.SetAttackStrengthTicks(40)
	breachPvP, _ := srv.AttackEntity(player, victim.EntityID)

	if breachPvP <= plainPvP*2.5 {
		t.Fatalf("Breach IV PvP damage (%v) did not penetrate armor vs plain mace (%v)", breachPvP, plainPvP)
	}
}

func TestVanillaInteractProtocol775LPVec3AndMissingEntityInteractions(t *testing.T) {
	// 1. DecodeInteractPacket decodes 26.1.2 LPVec3 TargetX/Y/Z and sets HasTarget=true, Action=InteractAt.
	raw := EncodeInteractPacket2612(42, HandMain, 0.125, 1.45, -0.25, true)
	pkt, err := DecodeInteractPacket(protocol.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeInteractPacket(26.1.2 LPVec3): %v", err)
	}
	if pkt.EntityID != 42 || pkt.Hand != HandMain || !pkt.HasTarget || pkt.Action != InteractActionInteractAt || !pkt.UsingSecondaryAction {
		t.Fatalf("decoded 26.1.2 packet = %+v", pkt)
	}
	if math.Abs(float64(pkt.TargetX)-0.125) > 0.01 || math.Abs(float64(pkt.TargetY)-1.45) > 0.01 || math.Abs(float64(pkt.TargetZ)+0.25) > 0.01 {
		t.Fatalf("decoded LPVec3 = (%v, %v, %v), want ~(0.125, 1.45, -0.25)", pkt.TargetX, pkt.TargetY, pkt.TargetZ)
	}

	// 2. End-to-end Armor Stand head-slot targeting via 26.1.2 PlayInteract LPVec3 (TargetY = 1.55).
	srv := newSurvivalTestServer(t)
	player, err := srv.RegisterPlayer(Profile{Name: "Interactor", UUID: OfflineUUID("Interactor")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(player, 8.5, feetY, 8.5, 0, 0, true)
	mainSlot := world.HotbarContainerOffset
	player.SetSelectedSlot(0)

	standID, err := srv.SpawnArmorStand(world.DimensionOverworld, 8.5, feetY, 10.0, 0)
	if err != nil {
		t.Fatalf("SpawnArmorStand: %v", err)
	}
	player.SetInventorySlot(mainSlot, world.NewNamedItemStack("minecraft:diamond_helmet", 1))
	equipPkt := EncodeInteractPacket2612(standID, HandMain, 0.0, 1.55, 0.0, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(equipPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(armor stand equip): %v", err)
	}
	standState, ok := srv.ArmorStandState(standID)
	if !ok || standState.Equipment[EquipmentSlotHead].ResolvedID() != "minecraft:diamond_helmet" {
		t.Fatalf("ArmorStand head slot = %+v, want minecraft:diamond_helmet", standState.Equipment[EquipmentSlotHead])
	}
	// Empty hand click at head height retrieves the helmet using decoded TargetY!
	retrievePkt := EncodeInteractPacket2612(standID, HandMain, 0.0, 1.55, 0.0, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(retrievePkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(armor stand retrieve): %v", err)
	}
	if player.InventorySlot(mainSlot).ResolvedID() != "minecraft:diamond_helmet" {
		t.Fatalf("expected empty-hand LPVec3 click at Y=1.55 to retrieve diamond_helmet, got %+v", player.InventorySlot(mainSlot))
	}

	// 3. Name Tag dispatch via InteractWithEntity (main hand) and 26.1.2 off-hand PlayInteract (Rabbit "Toast").
	pigID := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypePig),
		TypeName: MobTypePig,
		X:        9.5,
		Y:        feetY,
		Z:        8.5,
		OnGround: true,
	})
	player.SetInventorySlot(mainSlot, world.NewNamedItemStack(NameTagItemID, 2))
	SetSlotItemMeta(player, mainSlot, ItemMeta{CustomName: "Dinnerbone"})
	if handled, _, _ := srv.InteractWithEntity(player, pigID); !handled {
		t.Fatal("expected InteractWithEntity to apply renamed Name Tag to Pig")
	}
	if name := srv.GetMobCustomName2612(pigID); name != "Dinnerbone" {
		t.Fatalf("Pig custom name = %q, want Dinnerbone", name)
	}
	if !srv.IsMobPersistenceRequired2612(pigID) {
		t.Fatal("expected named Pig to have PersistenceRequired = true")
	}
	if rem := player.InventorySlot(mainSlot).Count; rem != 1 {
		t.Fatalf("main-hand name_tag count = %d, want 1", rem)
	}

	// Off-hand Name Tag ("Toast") on Rabbit via 26.1.2 LPVec3 packet!
	rabbitID, err := srv.SpawnRabbit(world.DimensionOverworld, 9.5, feetY, 9.0, false, RabbitVariantBrown, nil)
	if err != nil {
		t.Fatalf("SpawnRabbit: %v", err)
	}
	player.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack(NameTagItemID, 1))
	SetSlotItemMeta(player, OffHandContainerSlot, ItemMeta{CustomName: "Toast"})
	toastPkt := EncodeInteractPacket2612(rabbitID, HandOffHand, 0.1, 0.4, 0.1, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(toastPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(off-hand Toast tag): %v", err)
	}
	if rs, ok := srv.GetRabbitState(rabbitID); !ok || !rs.IsToast || rs.CustomName != "Toast" {
		t.Fatalf("Rabbit Toast state = %+v (ok=%v), want IsToast=true CustomName=Toast", rs, ok)
	}
	if !player.InventorySlot(OffHandContainerSlot).IsEmpty() {
		t.Fatalf("expected off-hand name_tag to be consumed, got %+v", player.InventorySlot(OffHandContainerSlot))
	}

	// 4. Creeper ignition dispatch: flint_and_steel (main hand) and fire_charge (off-hand).
	creeper1 := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeCreeper),
		TypeName: MobTypeCreeper,
		X:        9.5,
		Y:        feetY,
		Z:        8.5,
		OnGround: true,
	})
	player.SetInventorySlot(mainSlot, world.NewNamedItemStack("minecraft:flint_and_steel", 1))
	SetSlotItemMeta(player, mainSlot, ItemMeta{})
	if handled, _, _ := srv.InteractWithEntity(player, creeper1); !handled {
		t.Fatal("expected InteractWithEntity with flint_and_steel to ignite Creeper")
	}
	if !srv.IsCreeperIgnited(creeper1) {
		t.Fatal("expected creeper1 to be ignited")
	}
	if dmg := GetSlotItemMeta(player, mainSlot).Damage; dmg != 1 {
		t.Fatalf("flint_and_steel damage = %d, want 1", dmg)
	}

	creeper2 := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeCreeper),
		TypeName: MobTypeCreeper,
		X:        9.5,
		Y:        feetY,
		Z:        9.5,
		OnGround: true,
	})
	player.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:fire_charge", 2))
	fcPkt := EncodeInteractPacket2612(creeper2, HandOffHand, 0.0, 0.8, 0.1, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(fcPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(off-hand fire_charge on creeper): %v", err)
	}
	if !srv.IsCreeperIgnited(creeper2) {
		t.Fatal("expected creeper2 to be ignited by off-hand fire_charge")
	}
	if rem := player.InventorySlot(OffHandContainerSlot).Count; rem != 1 {
		t.Fatalf("off-hand fire_charge count = %d, want 1", rem)
	}

	// 5. Rabbit food dispatch: carrot (main hand) and dandelion (off-hand).
	rabbit2, err := srv.SpawnRabbit(world.DimensionOverworld, 8.5, feetY, 9.5, false, RabbitVariantWhite, nil)
	if err != nil {
		t.Fatalf("SpawnRabbit(2): %v", err)
	}
	player.SetInventorySlot(mainSlot, world.NewNamedItemStack("minecraft:carrot", 2))
	if handled, _, _ := srv.InteractWithEntity(player, rabbit2); !handled {
		t.Fatal("expected InteractWithEntity with carrot to feed Rabbit")
	}
	if srv.MobInLoveTicks(rabbit2) <= 0 {
		t.Fatal("expected rabbit2 to enter love mode after carrot")
	}
	if rem := player.InventorySlot(mainSlot).Count; rem != 1 {
		t.Fatalf("main-hand carrot count = %d, want 1", rem)
	}

	rabbit3, err := srv.SpawnRabbit(world.DimensionOverworld, 10.5, feetY, 8.5, false, RabbitVariantGold, nil)
	if err != nil {
		t.Fatalf("SpawnRabbit(3): %v", err)
	}
	player.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:dandelion", 2))
	rabOffPkt := EncodeInteractPacket2612(rabbit3, HandOffHand, 0.0, 0.3, 0.0, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(rabOffPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(off-hand dandelion on rabbit): %v", err)
	}
	if srv.MobInLoveTicks(rabbit3) <= 0 && srv.MobBreedCooldown(rabbit3) <= 0 {
		t.Fatal("expected rabbit3 to enter love mode or breed with nearby rabbit2 after off-hand dandelion")
	}
	if rem := player.InventorySlot(OffHandContainerSlot).Count; rem != 1 {
		t.Fatalf("off-hand dandelion count = %d, want 1", rem)
	}

	// 6. Leash Knot dispatch via 26.1.2 PlayInteract (both main hand & off-hand).
	fenceState, ok := world.DefaultBlockStateID("minecraft:oak_fence")
	if !ok || fenceState == 0 {
		t.Fatal("missing minecraft:oak_fence state")
	}
	srv.DimensionChunks(world.DimensionOverworld).SetBlock(9, int(feetY), 8, fenceState)
	cowLeash := srv.Entities().Add(&world.Entity{
		TypeID:   registry.EntityTypeIndex(MobTypeCow),
		TypeName: MobTypeCow,
		X:        9.5,
		Y:        feetY,
		Z:        8.5,
		OnGround: true,
	})
	if !srv.LeashMobToEntity(cowLeash, player.EntityID) {
		t.Fatal("LeashMobToEntity failed")
	}
	knotID, tied := srv.TieLeashedMobsToFence(player, world.DimensionOverworld, 9, int(feetY), 8)
	if knotID <= 0 || tied != 1 {
		t.Fatalf("TieLeashedMobsToFence = (%d, %d), want (>0, 1)", knotID, tied)
	}
	knotPkt := EncodeInteractPacket2612(knotID, HandOffHand, 0.0, 0.25, 0.0, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(knotPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(leash knot): %v", err)
	}
	if srv.Entities().Get(knotID) != nil {
		t.Fatal("expected interacting with leash knot to unleash cow and remove knot")
	}
	if srv.LeashHolderID(cowLeash) != 0 {
		t.Fatalf("cow still leashed to %d after interacting with leash knot", srv.LeashHolderID(cowLeash))
	}

	// 7. 26.1.2 unified PlayInteract with non-zero LPVec3 still opens Villager trading UI!
	vilID, err := srv.SpawnVillager(8.5, feetY, 7.5, VillagerProfessionLibrarian, 1)
	if err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	player.SetInventorySlot(mainSlot, world.ItemStack{})
	vilPkt := EncodeInteractPacket2612(vilID, HandMain, 0.05, 1.35, -0.05, false)
	if err := srv.HandlePlayerInteractPacket(player, protocol.NewReader(vilPkt)); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(26.1.2 villager): %v", err)
	}
	if srv.GetPlayerStat(player, StatTypeCustom, StatTalkedToVillager) == 0 {
		t.Fatal("expected 26.1.2 PlayInteract with non-zero LPVec3 to open Villager trading UI")
	}
}
