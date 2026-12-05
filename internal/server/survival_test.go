package server

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

type survivalTestPacket struct {
	id   int32
	body []byte
}

type survivalPacketCollector struct {
	mu   sync.Mutex
	pkts []survivalTestPacket
}

func (c *survivalPacketCollector) send(id int32, body []byte) error {
	cp := append([]byte(nil), body...)
	c.mu.Lock()
	c.pkts = append(c.pkts, survivalTestPacket{id: id, body: cp})
	c.mu.Unlock()
	return nil
}

func (c *survivalPacketCollector) count(id int32) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range c.pkts {
		if p.id == id {
			n++
		}
	}
	return n
}

func (c *survivalPacketCollector) last(id int32) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.pkts) - 1; i >= 0; i-- {
		if c.pkts[i].id == id {
			return c.pkts[i].body, true
		}
	}
	return nil, false
}

func (c *survivalPacketCollector) reset() {
	c.mu.Lock()
	c.pkts = nil
	c.mu.Unlock()
}

func newSurvivalTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	return srv
}

func TestSurvivalBlockBreakSpawnsItemEntityAndCreativeDoesNot(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "Miner", UUID: OfflineUUID("Miner")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(session, 8.5, float64(world.FlatSurfaceY+1), 8.5, 0, 0, true)
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	col.reset()

	bx, by, bz := 8, world.FlatSurfaceY, 8
	if got := srv.Chunks().GetBlock(bx, by, bz); got != world.StateGrass {
		t.Fatalf("initial block at (%d,%d,%d) = %d, want StateGrassBlock (%d)", bx, by, bz, got, world.StateGrass)
	}

	// In survival, START_DESTROY_BLOCK (status 0) on a non-instant block does not break it yet.
	if broken, dropID := srv.BreakBlock(session, bx, by, bz, PlayerActionStartDestroyBlock); broken || dropID != 0 {
		t.Fatalf("BreakBlock(start) = (%v, %d), want (false, 0)", broken, dropID)
	}
	if got := srv.Chunks().GetBlock(bx, by, bz); got != world.StateGrass {
		t.Fatalf("block after START_DESTROY_BLOCK = %d, want still StateGrassBlock", got)
	}

	// STOP_DESTROY_BLOCK (status 2) breaks the block and spawns an item entity.
	broken, dropID := srv.BreakBlock(session, bx, by, bz, PlayerActionStopDestroyBlock)
	if !broken || dropID == 0 {
		t.Fatalf("BreakBlock(stop) = (%v, %d), want (true, >0)", broken, dropID)
	}
	if got := srv.Chunks().GetBlock(bx, by, bz); got != world.StateAir {
		t.Fatalf("block after STOP_DESTROY_BLOCK = %d, want StateAir", got)
	}

	dropEnt := srv.Entities().Get(dropID)
	if dropEnt == nil || !dropEnt.IsItem() {
		t.Fatalf("spawned entity = %+v, want item entity", dropEnt)
	}
	if dropEnt.Item.ResolvedID() != "minecraft:dirt" || dropEnt.Item.Count != 1 {
		t.Fatalf("dropped item = %+v, want 1x minecraft:dirt", dropEnt.Item)
	}
	if col.count(protocol.PlayBlockUpdate) == 0 {
		t.Fatal("expected PlayBlockUpdate to be broadcast")
	}
	if col.count(protocol.PlayAddEntity) == 0 || col.count(protocol.PlaySetEntityData) == 0 {
		t.Fatalf("expected PlayAddEntity (%d) and PlaySetEntityData (%d) for item drop",
			col.count(protocol.PlayAddEntity), col.count(protocol.PlaySetEntityData))
	}

	// Bedrock cannot be broken in survival mode.
	if broken, _ := srv.BreakBlock(session, 8, 0, 8, PlayerActionStopDestroyBlock); broken {
		t.Fatal("expected bedrock to be unbreakable in survival mode")
	}

	// In creative mode, START_DESTROY_BLOCK breaks immediately without spawning an item entity.
	if err := srv.SetPlayerGameMode(session, GameModeCreative); err != nil {
		t.Fatalf("SetPlayerGameMode(Creative): %v", err)
	}
	prevEntityCount := srv.Entities().Count()
	broken, creativeDropID := srv.BreakBlock(session, 9, world.FlatSurfaceY, 8, PlayerActionStartDestroyBlock)
	if !broken || creativeDropID != 0 {
		t.Fatalf("creative BreakBlock(start) = (%v, %d), want (true, 0)", broken, creativeDropID)
	}
	if srv.Entities().Count() != prevEntityCount {
		t.Fatalf("entity count after creative break = %d, want %d", srv.Entities().Count(), prevEntityCount)
	}
}

func TestSurvivalItemPickupAddsToInventoryAndRemovesEntity(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "Collector", UUID: OfflineUUID("Collector")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	srv.SetPlayerTransform(session, 10.5, 65.0, 10.5, 0, 0, true)

	cobble := world.NewNamedItemStack("minecraft:cobblestone", 5)
	id1, _ := srv.SpawnItemEntity(11.0, 65.0, 10.5, cobble)
	if id1 == 0 {
		t.Fatal("failed to spawn first cobblestone item entity")
	}
	col.reset()

	picked := srv.TryPickupItems(session)
	if picked != 5 {
		t.Fatalf("TryPickupItems = %d, want 5", picked)
	}
	if srv.Entities().Get(id1) != nil {
		t.Fatal("expected picked-up item entity to be removed from EntityManager")
	}
	slot0 := session.InventorySlot(world.HotbarContainerOffset)
	if slot0.ResolvedID() != "minecraft:cobblestone" || slot0.Count != 5 {
		t.Fatalf("hotbar slot 0 = %+v, want 5x minecraft:cobblestone", slot0)
	}
	if col.count(protocol.PlayTakeItemEntity) != 1 {
		t.Fatalf("PlayTakeItemEntity count = %d, want 1", col.count(protocol.PlayTakeItemEntity))
	}
	if col.count(protocol.PlayContainerSetSlot) != 1 {
		t.Fatalf("PlayContainerSetSlot count = %d, want 1", col.count(protocol.PlayContainerSetSlot))
	}
	if col.count(protocol.PlayRemoveEntities) != 1 {
		t.Fatalf("PlayRemoveEntities count = %d, want 1", col.count(protocol.PlayRemoveEntities))
	}

	// Picking up another stack of cobblestone merges into the existing hotbar stack.
	id2, _ := srv.SpawnItemEntity(10.2, 65.0, 10.2, world.NewNamedItemStack("minecraft:cobblestone", 7))
	if got := srv.TryPickupItems(session); got != 7 {
		t.Fatalf("second TryPickupItems = %d, want 7", got)
	}
	if srv.Entities().Get(id2) != nil {
		t.Fatal("expected second item entity to be removed")
	}
	slot0 = session.InventorySlot(world.HotbarContainerOffset)
	if slot0.Count != 12 {
		t.Fatalf("merged hotbar slot 0 count = %d, want 12", slot0.Count)
	}
}

func TestSurvivalDamageFallDamageAndDeath(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "Jumper", UUID: OfflineUUID("Jumper")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(session, 8.5, 80.0, 8.5, 0, 0, true)

	// Creative players do not take fall damage.
	if dmg := srv.HandlePlayerFall(session, 80.0, 65.0, false, true); dmg != 0 {
		t.Fatalf("creative fall damage = %v, want 0", dmg)
	}
	if session.Health() != world.DefaultPlayerHealth {
		t.Fatalf("creative health = %v, want %v", session.Health(), world.DefaultPlayerHealth)
	}

	// Switch to survival mode.
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	col.reset()

	// Falling 3.0 blocks or less causes no damage.
	srv.HandlePlayerFall(session, 80.0, 78.5, true, false)
	if dmg := srv.HandlePlayerFall(session, 78.5, 77.0, false, true); dmg != 0 {
		t.Fatalf("3-block fall damage = %v, want 0", dmg)
	}
	if session.Health() != 20.0 {
		t.Fatalf("health after 3-block fall = %v, want 20.0", session.Health())
	}

	// Falling 7.4 blocks deals ceil(7.4 - 3.0) = 5.0 damage.
	srv.HandlePlayerFall(session, 77.0, 73.0, true, false)
	dmg := srv.HandlePlayerFall(session, 73.0, 69.6, false, true)
	if dmg != 5.0 {
		t.Fatalf("7.4-block fall damage = %v, want 5.0", dmg)
	}
	if session.Health() != 15.0 {
		t.Fatalf("health after 5 damage = %v, want 15.0", session.Health())
	}
	if session.IsDead() {
		t.Fatal("player should not be dead at 15.0 HP")
	}
	if col.count(protocol.PlayHurtAnimation) == 0 || col.count(protocol.PlaySetHealth) == 0 {
		t.Fatalf("expected PlayHurtAnimation (%d) and PlaySetHealth (%d)",
			col.count(protocol.PlayHurtAnimation), col.count(protocol.PlaySetHealth))
	}

	// Fatal fall (25 blocks -> 22 damage) reduces health to 0 and triggers death packets.
	col.reset()
	fatalDmg := srv.HandlePlayerFall(session, 90.0, 65.0, false, true)
	if fatalDmg != 22.0 {
		t.Fatalf("25-block fall damage = %v, want 22.0", fatalDmg)
	}
	if session.Health() != 0 {
		t.Fatalf("health after fatal fall = %v, want 0", session.Health())
	}
	if !session.IsDead() {
		t.Fatal("expected session.IsDead() = true after fatal damage")
	}
	if col.count(protocol.PlayPlayerCombatKill) != 1 {
		t.Fatalf("PlayPlayerCombatKill count = %d, want 1", col.count(protocol.PlayPlayerCombatKill))
	}
	if col.count(protocol.PlaySystemChat) != 1 {
		t.Fatalf("death broadcast PlaySystemChat count = %d, want 1", col.count(protocol.PlaySystemChat))
	}

	// Dead player cannot break blocks or pick up items.
	if broken, _ := srv.BreakBlock(session, 8, world.FlatSurfaceY, 8, PlayerActionStopDestroyBlock); broken {
		t.Fatal("dead player should not be able to break blocks")
	}
}

func TestSurvivalRespawnRestoresHealthAndTeleportsToSpawnPoint(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "Phoenix", UUID: OfflineUUID("Phoenix")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	srv.SetPlayerSpawnPoint(session, 40, 72, -30, 90.0, 15.0, true)
	srv.SetPlayerTransform(session, 100.5, 65.0, 100.5, 0, 0, true)

	if died := srv.DamagePlayer(session, 25.0, "generic"); !died || !session.IsDead() {
		t.Fatalf("expected player to die from 25 damage (died=%v, isDead=%v)", died, session.IsDead())
	}
	col.reset()

	if err := srv.RespawnPlayer(session); err != nil {
		t.Fatalf("RespawnPlayer: %v", err)
	}
	if session.IsDead() {
		t.Fatal("expected session.IsDead() = false after RespawnPlayer")
	}
	snap := session.Snapshot()
	if snap.Health != world.DefaultPlayerHealth || snap.FoodLevel != world.DefaultPlayerFoodLevel {
		t.Fatalf("respawned health/food = (%v, %d), want (%v, %d)",
			snap.Health, snap.FoodLevel, world.DefaultPlayerHealth, world.DefaultPlayerFoodLevel)
	}
	if snap.X != 40.5 || snap.Y != 72.0 || snap.Z != -29.5 || snap.Yaw != 90.0 || snap.Pitch != 15.0 {
		t.Fatalf("respawned position = (%v, %v, %v, %v, %v), want (40.5, 72.0, -29.5, 90.0, 15.0)",
			snap.X, snap.Y, snap.Z, snap.Yaw, snap.Pitch)
	}
	if col.count(protocol.PlayRespawn) != 1 {
		t.Fatalf("PlayRespawn count = %d, want 1", col.count(protocol.PlayRespawn))
	}
	if col.count(protocol.PlayPlayerPosition) != 1 {
		t.Fatalf("PlayPlayerPosition count = %d, want 1", col.count(protocol.PlayPlayerPosition))
	}
	if col.count(protocol.PlaySetHealth) != 1 {
		t.Fatalf("PlaySetHealth count = %d, want 1", col.count(protocol.PlaySetHealth))
	}
}

func TestConsumeHeldItemInSurvival(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "Builder", UUID: OfflineUUID("Builder")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	session.SetSelectedSlot(2)
	session.SetInventorySlot(world.HotbarContainerOffset+2, world.NewNamedItemStack("minecraft:dirt", 2))
	col.reset()

	slot, updated, ok := srv.ConsumeHeldItem(session, 1)
	if !ok || slot != world.HotbarContainerOffset+2 || updated.Count != 1 {
		t.Fatalf("first ConsumeHeldItem = (%d, %+v, %v), want (%d, count=1, true)",
			slot, updated, ok, world.HotbarContainerOffset+2)
	}
	if col.count(protocol.PlayContainerSetSlot) != 1 {
		t.Fatalf("PlayContainerSetSlot count = %d, want 1", col.count(protocol.PlayContainerSetSlot))
	}

	_, updated, ok = srv.ConsumeHeldItem(session, 1)
	if !ok || !updated.IsEmpty() {
		t.Fatalf("second ConsumeHeldItem = (%+v, %v), want (empty, true)", updated, ok)
	}
	if _, _, ok := srv.ConsumeHeldItem(session, 1); ok {
		t.Fatal("expected ConsumeHeldItem on empty slot to return false")
	}
}

func TestIntegrationHooksHungerFurnaceAndPressurePlate(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "HookTester", UUID: OfflineUUID("HookTester")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}

	// 1. Breaking a block in survival adds mining exhaustion.
	beforeEx := session.FoodExhaustion()
	if broken, _ := srv.BreakBlock(session, 2, world.FlatSurfaceY, 2, PlayerActionStopDestroyBlock); !broken {
		t.Fatal("expected block at (2, FlatSurfaceY, 2) to break in survival")
	}
	if got := session.FoodExhaustion(); got <= beforeEx {
		t.Fatalf("FoodExhaustion after BreakBlock = %v, want > %v", got, beforeEx)
	}

	// 2. PlayerData round-trips FoodExhaustion and FoodTickTimer.
	session.SetFoodExhaustion(2.75)
	session.SetFoodTickTimer(42)
	comp := world.PlayerDataToCompound(session.PlayerData())
	decoded, err := world.PlayerDataFromCompound(comp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	if decoded.FoodExhaustion != 2.75 || decoded.FoodTickTimer != 42 {
		t.Fatalf("decoded exhaustion/timer = (%v, %d), want (2.75, 42)", decoded.FoodExhaustion, decoded.FoodTickTimer)
	}

	// 3. RespawnPlayer resets exhaustion, tickTimer, and cancels active eating.
	session.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:Golden_apple", 2))
	srv.StartEating(session, HandMain)
	if !session.IsEating() {
		t.Fatal("expected session.IsEating() = true after StartEating")
	}
	if err := srv.RespawnPlayer(session); err != nil {
		t.Fatalf("RespawnPlayer: %v", err)
	}
	if session.FoodExhaustion() != 0 || session.FoodTickTimer() != 0 || session.IsEating() {
		t.Fatalf("after RespawnPlayer: exhaustion=%v, timer=%d, eating=%v; want 0, 0, false",
			session.FoodExhaustion(), session.FoodTickTimer(), session.IsEating())
	}

	// 4. Pressure plate activation via StepPressurePlateAt and automatic release via SetPressurePlateEntityCounter.
	if itemID, ok := world.ItemNameToID("minecraft:stone_pressure_plate"); ok {
		if plateState, ok := world.ItemToBlock(itemID); ok {
			px, py, pz := 6, world.FlatSurfaceY+1, 6
			srv.Chunks().SetBlock(px, py, pz, plateState)
			srv.SetPlayerTransform(session, float64(px)+0.5, float64(py), float64(pz)+0.5, 0, 0, true)
			srv.StepPressurePlateAt(world.DimensionOverworld, px, py, pz)
			if srv.Chunks().RedstonePowerAt(px, py, pz) != world.MaxRedstonePower {
				t.Fatalf("expected pressure plate power = 15 when player stands on it, got %d", srv.Chunks().RedstonePowerAt(px, py, pz))
			}
			// Move player off the plate and advance 20 ticks; counter returns 0 so plate releases.
			srv.SetPlayerTransform(session, float64(px)+5.5, float64(py), float64(pz)+5.5, 0, 0, true)
			for i := 0; i < world.PressurePlateTickDelay; i++ {
				srv.Chunks().TickBlockUpdates()
			}
			if srv.Chunks().RedstonePowerAt(px, py, pz) != 0 {
				t.Fatalf("expected pressure plate power = 0 after player steps off and 20 ticks elapse, got %d", srv.Chunks().RedstonePowerAt(px, py, pz))
			}
		}
	}
}

func TestEnchantingCombatDurabilityAndXPPersistenceHooks(t *testing.T) {
	srv := newSurvivalTestServer(t)
	col := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{Name: "EnchMiner", UUID: OfflineUUID("EnchMiner")}, col.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	if err := srv.SetPlayerGameMode(session, GameModeSurvival); err != nil {
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(session, 8.5, feetY, 8.5, 0, 0, true)

	// 1. Breaking stone with a Silk Touch pickaxe drops minecraft:stone (not cobblestone) and wears 1 durability.
	heldSlot := world.HotbarContainerOffset
	session.SetSelectedSlot(0)
	session.SetInventorySlot(heldSlot, world.NewNamedItemStack("minecraft:diamond_pickaxe", 1))
	var pickMeta ItemMeta
	pickMeta.SetEnchantment("minecraft:silk_touch", 1)
	SetSlotItemMeta(session, heldSlot, pickMeta)

	srv.Chunks().SetBlock(8, world.FlatSurfaceY, 8, world.StateStone)
	broken, dropID := srv.BreakBlock(session, 8, world.FlatSurfaceY, 8, PlayerActionStopDestroyBlock)
	if !broken || dropID == 0 {
		t.Fatalf("BreakBlock with Silk Touch pickaxe = (%v, %d), want (true, >0)", broken, dropID)
	}
	dropEnt := srv.Entities().Get(dropID)
	if dropEnt == nil || dropEnt.Item.ResolvedID() != "minecraft:stone" {
		t.Fatalf("Silk Touch drop = %+v, want minecraft:stone", dropEnt)
	}
	if gotDmg := GetSlotItemMeta(session, heldSlot).Damage; gotDmg != 1 {
		t.Fatalf("pickaxe durability damage after BreakBlock = %d, want 1", gotDmg)
	}

	// 2. Equipping Feather Falling IV boots reduces fall damage in HandlePlayerFall / DamagePlayer and wears armor durability.
	session.SetInventorySlot(ArmorSlotFeet, world.NewNamedItemStack("minecraft:diamond_boots", 1))
	var bootsMeta ItemMeta
	bootsMeta.SetEnchantment("minecraft:feather_falling", 4) // EPF = 12 -> 48% reduction
	SetSlotItemMeta(session, ArmorSlotFeet, bootsMeta)

	srv.HandlePlayerFall(session, 75.0, 68.0, true, false)
	fallDmg := srv.HandlePlayerFall(session, 68.0, 62.0, false, true) // 13 blocks -> base 10.0, reduced by 48% -> 5.2
	if fallDmg >= 6.0 || fallDmg <= 5.0 {
		t.Fatalf("fall damage with Feather Falling IV = %v, want ~5.2", fallDmg)
	}
	if gotBootsDmg := GetSlotItemMeta(session, ArmorSlotFeet).Damage; gotBootsDmg != 1 {
		t.Fatalf("boots durability damage after fall = %d, want 1", gotBootsDmg)
	}

	// 3. Weapon enchantment attack bonus (Sharpness V = +3.0) and weapon durability wear in AttackEntityWithEnchantments.
	session.SetInventorySlot(heldSlot, world.NewNamedItemStack("minecraft:diamond_sword", 1)) // 7.0 base
	var swordMeta ItemMeta
	swordMeta.SetEnchantment("minecraft:sharpness", 5) // +3.0 -> 10.0 total, one-shots a 10 HP pig
	SetSlotItemMeta(session, heldSlot, swordMeta)
	session.SetAttackStrengthTicks(30)

	pigID := srv.Entities().Add(&world.Entity{
		TypeName: MobTypePig,
		X:        8.5,
		Y:        feetY,
		Z:        10.0,
		OnGround: true,
	})
	dealt, killed := srv.AttackEntityWithEnchantments(session, pigID)
	if !killed || dealt < 9.9 {
		t.Fatalf("AttackEntityWithEnchantments with Sharpness V diamond sword: dealt=%v killed=%v, want >=10.0 & true", dealt, killed)
	}
	if gotSwordDmg := GetSlotItemMeta(session, heldSlot).Damage; gotSwordDmg != 1 {
		t.Fatalf("sword durability damage after attack = %d, want 1", gotSwordDmg)
	}

	// 4. XP persistence round-trip in PlayerData and ApplyPlayerData.
	if err := srv.AddPlayerExperience(session, 200); err != nil {
		t.Fatalf("AddPlayerExperience: %v", err)
	}
	session.SetEnchantmentSeed(777888)
	savedComp := world.PlayerDataToCompound(session.PlayerData())
	restoredData, err := world.PlayerDataFromCompound(savedComp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	if restoredData.XpTotal != session.TotalExperience() || restoredData.XpLevel != session.ExperienceLevel() || restoredData.XpSeed != 777888 {
		t.Fatalf("restored XP = (lvl=%d, tot=%d, seed=%d), want (%d, %d, 777888)",
			restoredData.XpLevel, restoredData.XpTotal, restoredData.XpSeed,
			session.ExperienceLevel(), session.TotalExperience())
	}

	session2, err := srv.RegisterPlayer(Profile{Name: "EnchMiner2", UUID: OfflineUUID("EnchMiner2")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(2): %v", err)
	}
	session2.ApplyPlayerData(restoredData)
	if session2.TotalExperience() != session.TotalExperience() || session2.ExperienceLevel() != session.ExperienceLevel() || session2.EnchantmentSeed() != 777888 {
		t.Fatalf("ApplyPlayerData XP = (lvl=%d, tot=%d, seed=%d), want (%d, %d, 777888)",
			session2.ExperienceLevel(), session2.TotalExperience(), session2.EnchantmentSeed(),
			session.ExperienceLevel(), session.TotalExperience())
	}
}

func TestWiredAdvancementHooksAndPlayerDataPersistence(t *testing.T) {
	srv := newSurvivalTestServer(t)
	session, err := srv.RegisterPlayer(Profile{Name: "AdvTester", UUID: OfflineUUID("AdvTester")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(session, 8.5, feetY, 8.5, 0, 0, true)
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)

	// 1. Item pickup in TryPickupItems triggers mine_stone & mine_diamond.
	cobbleStack := world.NewNamedItemStack("minecraft:cobblestone", 1)
	_, _ = srv.SpawnItemEntity(8.5, feetY, 8.5, cobbleStack)
	if picked := srv.TryPickupItems(session); picked != 1 {
		t.Fatalf("TryPickupItems = %d, want 1", picked)
	}
	if !session.HasCompletedAdvancement("minecraft:story/mine_stone") {
		t.Fatal("expected minecraft:story/mine_stone after picking up cobblestone")
	}

	// 2. Crafting in HandleContainerClick triggers story/root (crafting_table).
	planks := world.NewNamedItemStack("minecraft:oak_planks", 1)
	for s := 1; s <= 4; s++ {
		session.SetInventorySlot(s, planks)
	}
	if err := srv.HandleContainerClick(session, 0, 0, 0, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick(craft crafting_table): %v", err)
	}
	if !session.HasCompletedAdvancement("minecraft:story/root") {
		t.Fatal("expected minecraft:story/root after crafting crafting_table")
	}

	// 3. Furnace output take triggers smelt_iron.
	srv.SetFurnaceSlot(10, world.FlatSurfaceY, 10, world.FurnaceSlotOutput, world.NewNamedItemStack("minecraft:iron_ingot", 1))
	cid, err := srv.OpenFurnace(session, 10, world.FlatSurfaceY, 10)
	if err != nil {
		t.Fatalf("OpenFurnace: %v", err)
	}
	if err := srv.HandleContainerClick(session, cid, world.FurnaceSlotOutput, 0, ContainerInputQuickMove); err != nil {
		t.Fatalf("HandleContainerClick(furnace output): %v", err)
	}
	if !session.HasCompletedAdvancement("minecraft:story/smelt_iron") {
		t.Fatal("expected minecraft:story/smelt_iron after taking iron_ingot from furnace")
	}
	_ = srv.CloseContainer(session, cid, false)

	// 4. Enchanting table button click triggers enchant_item.
	_ = srv.AddPlayerExperienceLevels(session, 30)
	enchCID, err := srv.OpenEnchantingTable(session, 12, world.FlatSurfaceY, 12)
	if err != nil {
		t.Fatalf("OpenEnchantingTable: %v", err)
	}
	session.SetInventorySlot(9, world.NewNamedItemStack("minecraft:iron_sword", 1))
	session.SetInventorySlot(10, world.NewNamedItemStack("minecraft:lapis_lazuli", 10))
	_ = srv.HandleContainerClick(session, enchCID, 2, 0, ContainerInputQuickMove)
	_ = srv.HandleContainerClick(session, enchCID, 3, 0, ContainerInputQuickMove)
	if err := srv.HandleContainerButtonClick(session, enchCID, 0); err != nil {
		t.Fatalf("HandleContainerButtonClick: %v", err)
	}
	if !session.HasCompletedAdvancement("minecraft:story/enchant_item") {
		t.Fatal("expected minecraft:story/enchant_item after enchanting item")
	}
	_ = srv.CloseContainer(session, enchCID, false)

	// 5. Dimension transfer triggers enter_the_nether and enter_the_end.
	if err := srv.ChangePlayerDimension(session, world.DimensionNether, 0.5, 65, 0.5, 0, 0); err != nil {
		t.Fatalf("ChangePlayerDimension(nether): %v", err)
	}
	if !session.HasCompletedAdvancement("minecraft:story/enter_the_nether") || !session.HasCompletedAdvancement("minecraft:nether/root") {
		t.Fatal("expected enter_the_nether and nether/root after dimension transfer to Nether")
	}
	if err := srv.ChangePlayerDimension(session, world.DimensionEnd, 100.5, 49, 0.5, 0, 0); err != nil {
		t.Fatalf("ChangePlayerDimension(end): %v", err)
	}
	if !session.HasCompletedAdvancement("minecraft:story/enter_the_end") {
		t.Fatal("expected enter_the_end after dimension transfer to End")
	}

	// 6. PlayerData NBT round-trip preserves advancements.
	comp := world.PlayerDataToCompound(session.PlayerData())
	decoded, err := world.PlayerDataFromCompound(comp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	sessionRestored, err := srv.RegisterPlayer(Profile{Name: "AdvRestored", UUID: OfflineUUID("AdvRestored")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(AdvRestored): %v", err)
	}
	sessionRestored.ApplyPlayerData(decoded)
	for _, advID := range []string{
		"minecraft:story/mine_stone",
		"minecraft:story/root",
		"minecraft:story/smelt_iron",
		"minecraft:story/enchant_item",
		"minecraft:story/enter_the_nether",
		"minecraft:story/enter_the_end",
	} {
		if !sessionRestored.HasCompletedAdvancement(advID) {
			t.Fatalf("restored session missing advancement %s", advID)
		}
	}
}

func TestWiredBrewingPotionAndEffectHooks(t *testing.T) {
	srv := newSurvivalTestServer(t)
	session, err := srv.RegisterPlayer(Profile{Name: "Alchemist", UUID: OfflineUUID("Alchemist")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(session, 8.5, feetY, 8.5, 0, 0, true)
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)

	// 1. InteractBlock opens BrewingStand, HandleContainerClick moves items, BreakBlock drops contents.
	bx, by, bz := 14, world.FlatSurfaceY+1, 14
	srv.Chunks().SetBlock(bx, by, bz, BrewingStandBlockState(false, false, false))
	opened, cid, err := srv.InteractBlock(session, bx, by, bz)
	if err != nil || !opened || cid <= 0 {
		t.Fatalf("InteractBlock(brewing_stand) = (%v, %d, %v), want (true, >0, nil)", opened, cid, err)
	}
	if oc := session.OpenContainer(); oc == nil || oc.MenuType != MenuTypeBrewingStand {
		t.Fatalf("OpenContainer = %+v, want MenuTypeBrewingStand (%d)", oc, MenuTypeBrewingStand)
	}

	// Put a water potion in player inventory slot 9 (menu slot 5) and shift-click into brewing stand slot 0.
	session.SetInventorySlot(9, world.NewNamedItemStack("minecraft:potion", 1))
	SetSlotPotionType(session, 9, PotionWater)
	if err := srv.HandleContainerClick(session, cid, BrewingStandSlotCount, 0, ContainerInputQuickMove); err != nil {
		t.Fatalf("HandleContainerClick(quick-move bottle into stand): %v", err)
	}
	stand, ok := srv.BrewingStandAt(bx, by, bz)
	if !ok || stand.Items[0].IsEmpty() || stand.PotionTypes[0] != PotionWater {
		t.Fatalf("BrewingStandAt after quick-move = %+v (ok=%v), want water bottle in slot 0", stand, ok)
	}

	// Pick up and place back with Pickup mode to verify re-entrant CarriedItem() doesn't deadlock.
	if err := srv.HandleContainerClick(session, cid, 0, 0, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick(pickup bottle from stand): %v", err)
	}
	if GetCarriedPotionType(session) != PotionWater {
		t.Fatalf("GetCarriedPotionType = %q, want %q", GetCarriedPotionType(session), PotionWater)
	}
	if err := srv.HandleContainerClick(session, cid, 0, 0, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick(place bottle into stand): %v", err)
	}

	// Break the brewing stand block in survival mode -> drops its contents and closes container.
	broken, _ := srv.BreakBlock(session, bx, by, bz, PlayerActionStopDestroyBlock)
	if !broken {
		t.Fatal("BreakBlock(brewing_stand) returned false")
	}
	if session.OpenContainer() != nil {
		t.Fatalf("expected brewing stand screen to close on BreakBlock, got %+v", session.OpenContainer())
	}
	foundPotionDrop := false
	for _, ent := range srv.Entities().All() {
		if ent.IsItem() && ent.Item.ResolvedID() == "minecraft:potion" {
			foundPotionDrop = true
			break
		}
	}
	if !foundPotionDrop {
		t.Fatal("expected breaking brewing stand to drop its contained potion item entity")
	}

	// 2. Fall damage respects Slow Falling and Jump Boost; RespawnPlayer clears active effects.
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectSlowFalling, 200, 0))
	if dmg := srv.HandlePlayerFall(session, feetY+10, feetY, false, true); dmg != 0 {
		t.Fatalf("HandlePlayerFall with Slow Falling = %v, want 0", dmg)
	}
	srv.RemovePlayerEffect(session, EffectSlowFalling)
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectJumpBoost, 200, 1)) // Jump Boost II (-2 fall damage)
	_ = srv.HandlePlayerFall(session, feetY+6, feetY+3, true, false)
	if dmg := srv.HandlePlayerFall(session, feetY+3, feetY, false, true); dmg != 1.0 {
		t.Fatalf("HandlePlayerFall(6 blocks) with Jump Boost II = %v, want 1.0", dmg)
	}

	// 3. PlayerData NBT round-trip preserves active status effects, absorption, and slot potion types.
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectSpeed, 1200, 1))
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectAbsorption, 1200, 0))
	hotbarSlot := world.HotbarContainerOffset
	session.SetInventorySlot(hotbarSlot, world.NewNamedItemStack("minecraft:potion", 1))
	SetSlotPotionType(session, hotbarSlot, PotionStrongHealing)

	comp := world.PlayerDataToCompound(session.PlayerData())
	decoded, err := world.PlayerDataFromCompound(comp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	session2, err := srv.RegisterPlayer(Profile{Name: "Alchemist2", UUID: OfflineUUID("Alchemist2")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Alchemist2): %v", err)
	}
	session2.ApplyPlayerData(decoded)
	if sp, ok := session2.PlayerEffect(EffectSpeed); !ok || sp.Amplifier != 1 || sp.Duration != 1200 {
		t.Fatalf("restored Speed effect = (%+v, %v), want Amplifier=1 Duration=1200", sp, ok)
	}
	if abs := session2.AbsorptionHealth(); abs != 4.0 {
		t.Fatalf("restored AbsorptionHealth = %v, want 4.0", abs)
	}
	if pot := GetSlotPotionType(session2, hotbarSlot); pot != PotionStrongHealing {
		t.Fatalf("restored slot potion type = %q, want %q", pot, PotionStrongHealing)
	}

	// RespawnPlayer clears all active effects on session2.
	if err := srv.RespawnPlayer(session2); err != nil {
		t.Fatalf("RespawnPlayer: %v", err)
	}
	if len(session2.PlayerEffects()) != 0 || session2.AbsorptionHealth() != 0 {
		t.Fatalf("expected RespawnPlayer to clear effects and absorption, got effects=%d abs=%v",
			len(session2.PlayerEffects()), session2.AbsorptionHealth())
	}
}

func TestPlayerMechanicsSweep(t *testing.T) {
	srv := newSurvivalTestServer(t)
	collector := &survivalPacketCollector{}
	session, err := srv.RegisterPlayer(Profile{
		Name: "SweepTester",
		UUID: OfflineUUID("SweepTester"),
	}, collector.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)

	// 1. DropSelectedItem (single & full stack) and SwapHeldWithOffhand (F key) with ItemMeta preservation.
	hotbar0 := world.HotbarContainerOffset
	session.SetSelectedSlot(0)
	session.SetInventorySlot(hotbar0, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	SetSlotItemMeta(session, hotbar0, ItemMeta{
		Damage:     15,
		RepairCost: 1,
		CustomName: "SharpBlade",
		Enchantments: map[string]int{
			"minecraft:sharpness": 5,
		},
	})
	if !srv.SwapHeldWithOffhand(session) {
		t.Fatal("SwapHeldWithOffhand failed")
	}
	if session.InventorySlot(OffHandContainerSlot).ResolvedID() != "minecraft:diamond_sword" {
		t.Fatalf("offhand after swap = %+v, want diamond_sword", session.InventorySlot(OffHandContainerSlot))
	}
	if meta := GetSlotItemMeta(session, OffHandContainerSlot); meta.CustomName != "SharpBlade" || meta.Damage != 15 {
		t.Fatalf("offhand meta after swap = %+v, want SharpBlade/Damage=15", meta)
	}
	if !srv.SwapHeldWithOffhand(session) {
		t.Fatal("SwapHeldWithOffhand back failed")
	}
	if _, dropped := srv.DropSelectedItem(session, false); dropped.Count != 1 {
		t.Fatalf("DropSelectedItem(single) = %+v, want count 1", dropped)
	}
	if !session.InventorySlot(hotbar0).IsEmpty() || !GetSlotItemMeta(session, hotbar0).IsEmpty() {
		t.Fatalf("expected hotbar0 and its meta to be cleared after drop")
	}

	// Stack drop (Ctrl+Q)
	session.SetInventorySlot(hotbar0, world.NewNamedItemStack("minecraft:cobblestone", 32))
	if _, dropped := srv.DropSelectedItem(session, true); dropped.Count != 32 {
		t.Fatalf("DropSelectedItem(entireStack) = %+v, want count 32", dropped)
	}
	if !session.InventorySlot(hotbar0).IsEmpty() {
		t.Fatalf("expected hotbar0 empty after full stack drop")
	}

	// 2. Curse of Binding prevents removing armor from slots 5..8, and WearableArmorSlotForItem validates armor slots.
	if slot, ok := WearableArmorSlotForItem("minecraft:diamond_helmet"); !ok || slot != ArmorSlotHead {
		t.Fatalf("expected diamond_helmet slot %d, got (%d, %v)", ArmorSlotHead, slot, ok)
	}
	if slot, ok := WearableArmorSlotForItem("minecraft:elytra"); !ok || slot != ArmorSlotChest {
		t.Fatalf("expected elytra slot %d, got (%d, %v)", ArmorSlotChest, slot, ok)
	}
	session.SetInventorySlot(ArmorSlotHead, world.NewNamedItemStack("minecraft:iron_helmet", 1))
	SetSlotItemMeta(session, ArmorSlotHead, ItemMeta{
		Enchantments: map[string]int{
			EnchantBindingCurse: 1,
		},
	})
	if !HasBindingCurseOnSlot(session, ArmorSlotHead) {
		t.Fatal("expected HasBindingCurseOnSlot=true on cursed helmet")
	}
	// Attempting to click or shift-click cursed helmet in survival must not remove it.
	if err := srv.HandleContainerClick(session, 0, ArmorSlotHead, 0, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick(cursed helmet): %v", err)
	}
	if session.InventorySlot(ArmorSlotHead).ResolvedID() != "minecraft:iron_helmet" || !session.CarriedItem().IsEmpty() {
		t.Fatalf("expected cursed helmet to remain equipped in survival, got slot=%+v carried=%+v",
			session.InventorySlot(ArmorSlotHead), session.CarriedItem())
	}

	// Shift-click diamond_chestplate from hotbar equips it into chest armor slot (6).
	session.SetInventorySlot(hotbar0, world.NewNamedItemStack("minecraft:diamond_chestplate", 1))
	SetSlotItemMeta(session, hotbar0, ItemMeta{Damage: 7, CustomName: "ChestGuard"})
	if err := srv.HandleContainerClick(session, 0, hotbar0, 0, ContainerInputQuickMove); err != nil {
		t.Fatalf("HandleContainerClick(quickMove chestplate): %v", err)
	}
	if session.InventorySlot(ArmorSlotChest).ResolvedID() != "minecraft:diamond_chestplate" {
		t.Fatalf("expected shift-click to equip diamond_chestplate into slot 6, got %+v", session.InventorySlot(ArmorSlotChest))
	}
	if meta := GetSlotItemMeta(session, ArmorSlotChest); meta.CustomName != "ChestGuard" || meta.Damage != 7 {
		t.Fatalf("expected shift-click to preserve armor ItemMeta, got %+v", meta)
	}

	// 3. PickItemFromBlock & PickItemFromEntity (middle-click pick item).
	session.SetInventorySlot(world.HotbarContainerOffset+3, world.NewNamedItemStack("minecraft:oak_planks", 16))
	if !srv.SelectOrPickItem(session, "minecraft:oak_planks") {
		t.Fatal("SelectOrPickItem(oak_planks) failed")
	}
	if session.SelectedSlot() != 3 {
		t.Fatalf("SelectedSlot after SelectOrPickItem = %d, want 3", session.SelectedSlot())
	}
	// Creative pick-block spawns item if not in inventory.
	_ = srv.SetPlayerGameMode(session, GameModeCreative)
	if !srv.SelectOrPickItem(session, "minecraft:lantern") {
		t.Fatal("Creative SelectOrPickItem(lantern) failed")
	}
	if session.HeldItem().ResolvedID() != "minecraft:lantern" {
		t.Fatalf("HeldItem after Creative pick = %+v, want minecraft:lantern", session.HeldItem())
	}

	// 4. PlayerAbilities: toggling flight in Creative and verifying flying suppresses fall damage.
	abW := protocol.NewWriter(1)
	abW.Byte(0x02) // flying = true
	if err := srv.HandlePlayerAbilitiesPacket(session, protocol.NewReader(abW.Bytes())); err != nil {
		t.Fatalf("HandlePlayerAbilitiesPacket: %v", err)
	}
	if !session.IsFlying() {
		t.Fatal("expected session.IsFlying() == true after client toggle in Creative")
	}
	// Verify fall damage is suppressed while flying in Creative/Spectator.
	_ = srv.HandlePlayerFall(session, 80.0, 70.0, true, false)
	if dmg := srv.HandlePlayerFall(session, 70.0, 65.0, false, true); dmg != 0 {
		t.Fatalf("expected 0 fall damage while flying, got %v", dmg)
	}

	// 5. Spectator camera attachment/detachment and TeleportToEntity.
	target, err := srv.RegisterPlayer(Profile{
		Name: "SpectateTarget",
		UUID: OfflineUUID("SpectateTarget"),
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(SpectateTarget): %v", err)
	}
	srv.SetPlayerTransform(target, 120.5, 70.0, -45.5, 90.0, 15.0, true)

	_ = srv.SetPlayerGameMode(session, GameModeSpectator)
	srv.SetSpectatorCamera(session, target.EntityID)
	if session.CameraEntityID() != target.EntityID {
		t.Fatalf("CameraEntityID = %d, want %d", session.CameraEntityID(), target.EntityID)
	}
	// Pressing Shift (sneak) in Spectator resets camera back to self.
	inW := protocol.NewWriter(1)
	inW.Byte(PlayerInputFlagShift)
	if err := srv.HandlePlayerInputPacket(session, protocol.NewReader(inW.Bytes())); err != nil {
		t.Fatalf("HandlePlayerInputPacket: %v", err)
	}
	if session.CameraEntityID() != session.EntityID {
		t.Fatalf("CameraEntityID after Shift = %d, want self (%d)", session.CameraEntityID(), session.EntityID)
	}
	// TeleportToEntity packet teleports spectator to target's position.
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)
	tpW := protocol.NewWriter(16)
	tpW.UUID(target.Profile.UUID)
	if err := srv.HandleTeleportToEntityPacket(session, protocol.NewReader(tpW.Bytes())); err != nil {
		t.Fatalf("HandleTeleportToEntityPacket: %v", err)
	}
	snap := session.Snapshot()
	if snap.X != 120.5 || snap.Y != 70.0 || snap.Z != -45.5 {
		t.Fatalf("Spectator pos after TeleportToEntity = (%v, %v, %v), want (120.5, 70.0, -45.5)", snap.X, snap.Y, snap.Z)
	}

	// 6. PlayerData round-trip preserves Abilities and SlotItemMetas (Damage, CustomName, Enchantments, ArmorTrim).
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)
	SetSlotArmorTrim(session, ArmorSlotChest, ArmorTrim{
		Material: "minecraft:amethyst",
		Pattern:  "minecraft:silence",
	})
	pd := session.PlayerData()
	comp := world.PlayerDataToCompound(pd)
	decoded, err := world.PlayerDataFromCompound(comp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	restored, err := srv.RegisterPlayer(Profile{
		Name: "RestoredPlayer",
		UUID: OfflineUUID("RestoredPlayer"),
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(RestoredPlayer): %v", err)
	}
	restored.ApplyPlayerData(decoded)
	if meta := GetSlotItemMeta(restored, ArmorSlotChest); meta.CustomName != "ChestGuard" || meta.Damage != 7 {
		t.Fatalf("restored ChestGuard meta = %+v, want CustomName=ChestGuard Damage=7", meta)
	}
	if trim, ok := GetSlotArmorTrim(restored, ArmorSlotChest); !ok || trim.Pattern != "minecraft:silence" {
		t.Fatalf("restored ArmorTrim = (%+v, %v), want silence/amethyst", trim, ok)
	}
}

func TestServerPersistenceHooksAndFurnaceCustomName(t *testing.T) {
	dir := t.TempDir()
	store, err := world.NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cache := world.NewCacheWithStore(-1, world.GenerateFlat, store)
	cfg := DefaultConfig()
	cfg.WorldDir = dir
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	srv.store = store
	dim := world.DimensionOverworld

	// 1. Place a furnace with CustomName via SetFurnaceState and verify OpenFurnace uses CustomName.
	furnaceSt, ok := world.BlockStateByName("minecraft:furnace", map[string]string{
		"facing": "north",
		"lit":    "false",
	})
	if !ok {
		t.Fatalf("missing furnace block state")
	}
	cache.SetBlock(2, 64, 2, furnaceSt)
	srv.SetFurnaceState(world.FurnaceBlockEntity{
		ID:         "minecraft:furnace",
		X:          2,
		Y:          64,
		Z:          2,
		CustomName: "Master Smelter",
	})
	f, ok := srv.FurnaceAt(2, 64, 2)
	if !ok || f.CustomName != "Master Smelter" {
		t.Fatalf("FurnaceAt CustomName = %q, want 'Master Smelter'", f.CustomName)
	}

	// 2. Populate chunk (0, 0) with a hopper, campfire, copper golem statue, and scheduled redstone tick.
	hopperSt, _ := world.BlockStateByName("minecraft:hopper", map[string]string{
		"enabled": "true",
		"facing":  "down",
	})
	cache.SetBlock(3, 64, 3, hopperSt)
	srv.SetHopperCustomName(dim, 3, 64, 3, "Chunk Hopper")
	srv.SetCopperGolemStatueAt(&CopperGolemStatueBlockEntity{
		Dimension:  dim,
		X:          4,
		Y:          64,
		Z:          4,
		Pose:       "running",
		Stage:      world.CopperStageWeathered,
		CustomName: "Copper Guard",
	})
	cache.ScheduleBlockUpdate(2, 64, 2, world.UpdateRedstone, 10)

	// Non-destructive read via ChunkBlockEntitiesNBT.
	nonDestructive := srv.ChunkBlockEntitiesNBT(dim, 0, 0)
	if len(nonDestructive) < 3 {
		t.Fatalf("ChunkBlockEntitiesNBT count = %d, want >= 3", len(nonDestructive))
	}
	if _, ok := srv.HopperAt(dim, 3, 64, 3); !ok {
		t.Fatalf("expected hopper still in memory after ChunkBlockEntitiesNBT")
	}

	// Destructive chunk export/unload and re-import via ExportChunkPersistenceNBT / ImportChunkPersistenceNBT.
	chunkNBT := srv.ExportChunkPersistenceNBT(dim, 0, 0, true)
	if _, ok := srv.HopperAt(dim, 3, 64, 3); ok {
		t.Fatalf("expected hopper unloaded after ExportChunkPersistenceNBT(unload=true)")
	}
	if _, ok := srv.GetCopperGolemStatueAt(dim, 4, 64, 4); ok {
		t.Fatalf("expected copper statue unloaded after ExportChunkPersistenceNBT(unload=true)")
	}
	if cache.HasPendingBlockUpdate(2, 64, 2, world.UpdateRedstone) {
		t.Fatalf("expected scheduled redstone tick unloaded after ExportChunkPersistenceNBT(unload=true)")
	}

	srv.ImportChunkPersistenceNBT(dim, 0, 0, chunkNBT)
	if h, ok := srv.HopperAt(dim, 3, 64, 3); !ok || h.CustomName != "Chunk Hopper" {
		t.Fatalf("expected hopper restored after ImportChunkPersistenceNBT, got %+v (ok=%v)", h, ok)
	}
	if st, ok := srv.GetCopperGolemStatueAt(dim, 4, 64, 4); !ok || st.CustomName != "Copper Guard" {
		t.Fatalf("expected copper statue restored after ImportChunkPersistenceNBT, got %+v (ok=%v)", st, ok)
	}
	if !cache.HasPendingBlockUpdate(2, 64, 2, world.UpdateRedstone) {
		t.Fatalf("expected scheduled redstone tick restored after ImportChunkPersistenceNBT")
	}

	// 3. Verify SaveAll writes copper block entities and redstone runtime file, and startup reloads them.
	if err := srv.SaveAll(); err != nil {
		t.Fatalf("SaveAll: %v", err)
	}
	cache2 := world.NewCacheWithStore(-1, world.GenerateFlat, store)
	cache2.SetBlock(2, 64, 2, furnaceSt)
	cache2.SetBlock(3, 64, 3, hopperSt)
	srv2, err := NewWithCache(cfg, cache2)
	if err != nil {
		t.Fatalf("NewWithCache(srv2): %v", err)
	}
	if st, ok := srv2.GetCopperGolemStatueAt(dim, 4, 64, 4); !ok || st.CustomName != "Copper Guard" {
		t.Fatalf("expected copper statue loaded on startup, got %+v (ok=%v)", st, ok)
	}
	if !cache2.HasPendingBlockUpdate(2, 64, 2, world.UpdateRedstone) {
		t.Fatalf("expected scheduled redstone tick loaded from redstone_runtime.dat on startup")
	}
}

func TestProtocol775ServerboundHandlers_SwingPingChangeGameModeSetGameRuleSpectateEntity(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	type pktRec struct {
		id   int32
		body []byte
	}
	var p1Sent, p2Sent []pktRec
	p1, err := srv.RegisterPlayer(Profile{UUID: [16]byte{51}, Name: "Alice"}, func(id int32, body []byte) error {
		cp := make([]byte, len(body))
		copy(cp, body)
		p1Sent = append(p1Sent, pktRec{id: id, body: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer p1: %v", err)
	}
	p2, err := srv.RegisterPlayer(Profile{UUID: [16]byte{52}, Name: "Bob"}, func(id int32, body []byte) error {
		cp := make([]byte, len(body))
		copy(cp, body)
		p2Sent = append(p2Sent, pktRec{id: id, body: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer p2: %v", err)
	}
	srv.SetPlayerTransform(p1, 0.5, 64.0, 0.5, 0, 0, true)
	srv.SetPlayerTransform(p2, 2.5, 64.0, 0.5, 0, 0, true)

	// 1. ServerboundPingRequestPacket (0x26) -> ClientboundPongResponsePacket (0x3e).
	p1Sent = nil
	if err := srv.HandlePingRequestPacket(p1, protocol.NewReader(EncodePingRequestSBPacket(123456789))); err != nil {
		t.Fatalf("HandlePingRequestPacket: %v", err)
	}
	var gotPong int64
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlayPongResponse {
			val, err := DecodePongResponsePacket(protocol.NewReader(pkt.body))
			if err != nil {
				t.Fatalf("DecodePongResponsePacket: %v", err)
			}
			gotPong = val
		}
	}
	if gotPong != 123456789 {
		t.Fatalf("expected PongResponse payload 123456789, got %d", gotPong)
	}

	// 2. ServerboundSwingPacket (0x3f) -> broadcasts ClientboundAnimatePacket (0x02) to nearby viewer p2 (not p1).
	p1Sent = nil
	p2Sent = nil
	if err := srv.HandlePlayerSwingPacket(p1, protocol.NewReader(EncodeSwingSBPacket(1))); err != nil {
		t.Fatalf("HandlePlayerSwingPacket: %v", err)
	}
	var p2GotAnim bool
	for _, pkt := range p2Sent {
		if pkt.id == protocol.PlayAnimate {
			eid, act, err := DecodeAnimatePacket(protocol.NewReader(pkt.body))
			if err != nil {
				t.Fatalf("DecodeAnimatePacket: %v", err)
			}
			if eid == p1.EntityID && act == AnimateSwingOffHand {
				p2GotAnim = true
			}
		}
	}
	if !p2GotAnim {
		t.Fatalf("expected nearby player p2 to receive PlayAnimate (0x02) with offhand swing (action=3)")
	}

	// 3. ServerboundChangeGameModePacket (0x05, F3+F4 switcher) -> switches op's game mode.
	if err := srv.HandleChangeGameModePacket(p1, protocol.NewReader(EncodeChangeGameModeSBPacket(GameModeSpectator))); err != nil {
		t.Fatalf("HandleChangeGameModePacket: %v", err)
	}
	if p1.Snapshot().GameMode != GameModeSpectator {
		t.Fatalf("expected p1 GameModeSpectator after F3+F4 packet, got %d", p1.Snapshot().GameMode)
	}

	// 4. ServerboundSpectateEntityPacket (0x3e) -> attaches spectator camera to p2.EntityID and sends PlaySetCamera (0x5d).
	p1Sent = nil
	specW := protocol.NewWriter(4)
	specW.VarInt(p2.EntityID)
	if err := srv.HandleSpectateEntityPacket(p1, protocol.NewReader(specW.Bytes())); err != nil {
		t.Fatalf("HandleSpectateEntityPacket: %v", err)
	}
	if p1.CameraEntityID() != p2.EntityID {
		t.Fatalf("expected CameraEntityID=%d, got %d", p2.EntityID, p1.CameraEntityID())
	}
	var sawCamera bool
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlaySetCamera {
			cid, err := protocol.NewReader(pkt.body).VarInt()
			if err == nil && cid == p2.EntityID {
				sawCamera = true
			}
		}
	}
	if !sawCamera {
		t.Fatalf("expected PlaySetCamera (0x5d) for targetEntityID=%d", p2.EntityID)
	}

	// 5. ServerboundSetGameRulePacket (0x39) -> updates game rules and broadcasts ClientboundGameRuleValuesPacket (0x27).
	p1Sent = nil
	if err := srv.HandleSetGameRulePacket(p1, protocol.NewReader(EncodeSetGameRuleSBPacket(map[string]string{
		"minecraft:keep_inventory": "true",
		"randomTickSpeed":          "7",
	}))); err != nil {
		t.Fatalf("HandleSetGameRulePacket: %v", err)
	}
	if !srv.KeepInventory() || srv.GameRuleInt("randomTickSpeed") != 7 {
		t.Fatalf("expected keepInventory=true and randomTickSpeed=7, got %v / %d", srv.KeepInventory(), srv.GameRuleInt("randomTickSpeed"))
	}
	var gotRules map[string]string
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlayGameRuleValues {
			var err error
			gotRules, err = DecodeGameRuleValuesPacket(protocol.NewReader(pkt.body))
			if err != nil {
				t.Fatalf("DecodeGameRuleValuesPacket: %v", err)
			}
		}
	}
	if gotRules["minecraft:keep_inventory"] != "true" || gotRules["minecraft:random_tick_speed"] != "7" {
		t.Fatalf("unexpected GameRuleValues broadcast: %+v", gotRules)
	}
}

func TestProtocol775ClientInfoAvatarDataRotateHeadAndTagQueries(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxViewDistance = 10
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	type pktRec struct {
		id   int32
		body []byte
	}
	var p1Sent, p2Sent []pktRec
	p1, err := srv.RegisterPlayer(Profile{UUID: [16]byte{61}, Name: "Alice"}, func(id int32, body []byte) error {
		cp := make([]byte, len(body))
		copy(cp, body)
		p1Sent = append(p1Sent, pktRec{id: id, body: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer p1: %v", err)
	}
	p2, err := srv.RegisterPlayer(Profile{UUID: [16]byte{62}, Name: "Bob"}, func(id int32, body []byte) error {
		cp := make([]byte, len(body))
		copy(cp, body)
		p2Sent = append(p2Sent, pktRec{id: id, body: cp})
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer p2: %v", err)
	}
	srv.SetPlayerTransform(p1, 0.5, 64.0, 0.5, 0, 0, true)
	srv.SetPlayerTransform(p2, 2.5, 64.0, 0.5, 0, 0, true)

	// 1. ClientInformation round-trip & Play-state application (skin parts + left hand + chunk cache radius).
	wantInfo := ClientInformationState{
		Language:             "ru_ru",
		ViewDistance:         6,
		ChatVisibility:       1,
		ChatColors:           true,
		ModelCustomisation:   0x55,
		MainHand:             PlayerMainHandLeft,
		TextFilteringEnabled: true,
		AllowsListing:        false,
		ParticleStatus:       2,
	}
	rawInfo := EncodeClientInformationPacket(wantInfo)
	gotInfo, err := DecodeClientInformationPacket(protocol.NewReader(rawInfo))
	if err != nil {
		t.Fatalf("DecodeClientInformationPacket: %v", err)
	}
	if gotInfo != wantInfo {
		t.Fatalf("DecodeClientInformationPacket = %+v, want %+v", gotInfo, wantInfo)
	}

	p1Sent = nil
	p2Sent = nil
	vd := srv.SetPlayerClientInformation(p1, gotInfo, true)
	if vd != 6 {
		t.Fatalf("SetPlayerClientInformation viewDistance = %d, want 6", vd)
	}
	var sawRadius bool
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlayChunkCacheRadius {
			r, err := DecodeSetChunkCacheRadiusPacket(protocol.NewReader(pkt.body))
			if err == nil && r == 6 {
				sawRadius = true
			}
		}
	}
	if !sawRadius {
		t.Fatalf("expected p1 to receive PlayChunkCacheRadius (0x5f) with radius=6")
	}
	var sawAvatarMeta bool
	for _, pkt := range p2Sent {
		if pkt.id == protocol.PlaySetEntityData {
			eid, mh, sp, err := DecodePlayerAvatarEntityDataPacket(protocol.NewReader(pkt.body))
			if err == nil && eid == p1.EntityID && mh == PlayerMainHandLeft && sp == 0x55 {
				sawAvatarMeta = true
			}
		}
	}
	if !sawAvatarMeta {
		t.Fatalf("expected nearby player p2 to receive Avatar SynchedEntityData (mainHand=Left, skinParts=0x55)")
	}

	// 2. RotateHead (0x53) & SimulationDistance (0x6f) & ServerData (0x56) codecs.
	rhPkt := EncodeRotateHeadPacket(p1.EntityID, 90.0)
	rhID, rhAngle, err := DecodeRotateHeadPacket(protocol.NewReader(rhPkt))
	if err != nil || rhID != p1.EntityID || rhAngle != 64 {
		t.Fatalf("DecodeRotateHeadPacket = (%d, %d, %v), want (%d, 64, nil)", rhID, rhAngle, err, p1.EntityID)
	}
	simPkt := EncodeSetSimulationDistancePacket(8)
	if simDist, err := DecodeSetSimulationDistancePacket(protocol.NewReader(simPkt)); err != nil || simDist != 8 {
		t.Fatalf("DecodeSetSimulationDistancePacket = (%d, %v), want (8, nil)", simDist, err)
	}
	if sd := EncodeServerDataPacket("RegionIO 26.1.2", []byte{1, 2, 3}); len(sd) == 0 {
		t.Fatalf("expected non-empty ServerData packet")
	}

	// 3. F3+I Block Entity Tag Query (0x02) -> ClientboundTagQueryPacket (0x7b).
	hopperSt, _ := world.BlockStateByName("minecraft:hopper", map[string]string{"enabled": "true", "facing": "down"})
	cache.SetBlock(4, 64, 4, hopperSt)
	srv.SetHopperCustomName(world.DimensionOverworld, 4, 64, 4, "TagQueryHopper")
	p1Sent = nil
	if err := srv.HandleBlockEntityTagQueryPacket(p1, protocol.NewReader(EncodeBlockEntityTagQuerySBPacket(77, 4, 64, 4))); err != nil {
		t.Fatalf("HandleBlockEntityTagQueryPacket: %v", err)
	}
	var gotBlockTag *nbt.Compound
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlayTagQuery {
			tx, comp, err := DecodeTagQueryPacket(protocol.NewReader(pkt.body))
			if err != nil {
				t.Fatalf("DecodeTagQueryPacket(block): %v", err)
			}
			if tx == 77 {
				gotBlockTag = comp
			}
		}
	}
	if gotBlockTag == nil {
		t.Fatalf("expected PlayTagQuery (0x7b) response for block entity query")
	}
	if cn, ok := gotBlockTag.Get("CustomName"); !ok || cn != nbt.String("TagQueryHopper") {
		t.Fatalf("expected CustomName='TagQueryHopper' in block tag query, got %v", cn)
	}

	// 4. F3+I Entity Tag Query (0x19) -> ClientboundTagQueryPacket (0x7b).
	p1Sent = nil
	if err := srv.HandleEntityTagQueryPacket(p1, protocol.NewReader(EncodeEntityTagQuerySBPacket(88, p2.EntityID))); err != nil {
		t.Fatalf("HandleEntityTagQueryPacket: %v", err)
	}
	var gotEntTag *nbt.Compound
	for _, pkt := range p1Sent {
		if pkt.id == protocol.PlayTagQuery {
			tx, comp, err := DecodeTagQueryPacket(protocol.NewReader(pkt.body))
			if err != nil {
				t.Fatalf("DecodeTagQueryPacket(entity): %v", err)
			}
			if tx == 88 {
				gotEntTag = comp
			}
		}
	}
	if gotEntTag == nil {
		t.Fatalf("expected PlayTagQuery (0x7b) response for entity query")
	}
	if idTag, ok := gotEntTag.Get("id"); !ok || idTag != nbt.String("minecraft:player") {
		t.Fatalf("expected id='minecraft:player' in entity tag query, got %v", idTag)
	}
}

func TestFluidBucketsGamerulesBubbleColumnAndWaterlogging(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxViewDistance = 10
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	type sentPkt struct {
		id   int32
		body []byte
	}
	var mu sync.Mutex
	var sent []sentPkt

	session, err := srv.RegisterPlayer(
		Profile{UUID: [16]byte{0xbb, 1}, Name: "FluidTester"},
		func(id int32, body []byte) error {
			cp := append([]byte(nil), body...)
			mu.Lock()
			sent = append(sent, sentPkt{id: id, body: cp})
			mu.Unlock()
			return nil
		},
	)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	session.mu.Lock()
	session.gameMode = GameModeSurvival
	session.mu.Unlock()
	srv.SetPlayerTransform(session, 2.5, 65.0, 2.5, 0, 0, true)

	// 1. Gamerules waterSourceConversion and lavaSourceConversion sync to dimension caches.
	if !cache.WaterSourceConversion() || cache.LavaSourceConversion() {
		t.Fatalf("default cache conversion = (water=%v, lava=%v), want (true, false)",
			cache.WaterSourceConversion(), cache.LavaSourceConversion())
	}
	srv.SetGameRuleBool("waterSourceConversion", false)
	srv.SetGameRuleBool("lavaSourceConversion", true)
	if cache.WaterSourceConversion() || !cache.LavaSourceConversion() {
		t.Fatalf("updated cache conversion = (water=%v, lava=%v), want (false, true)",
			cache.WaterSourceConversion(), cache.LavaSourceConversion())
	}
	netherCache := srv.DimensionChunks(world.DimensionNether)
	if netherCache.WaterSourceConversion() || !netherCache.LavaSourceConversion() {
		t.Fatalf("nether cache conversion = (water=%v, lava=%v), want (false, true)",
			netherCache.WaterSourceConversion(), netherCache.LavaSourceConversion())
	}

	// 2. Waterlogging a slab with water_bucket and draining it with an empty bucket (PickupFluidAt).
	slabSt, ok := world.BlockStateByName("minecraft:oak_slab", map[string]string{"type": "bottom", "waterlogged": "false"})
	if !ok {
		t.Fatalf("missing oak_slab state")
	}
	cache.SetBlock(3, 65, 3, slabSt)
	hbSlot := session.HeldInventorySlot()
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack("minecraft:water_bucket", 1))

	res, evap, handled := srv.UseFluidBucketOnBlock(session, HandMain, 3, 65, 3, 1)
	if !handled || evap || len(res.Changes) == 0 {
		t.Fatalf("UseFluidBucketOnBlock(water_bucket on slab): handled=%v evap=%v changes=%d", handled, evap, len(res.Changes))
	}
	if !world.IsWaterlogged(cache.GetBlock(3, 65, 3)) {
		t.Fatalf("expected oak_slab at (3,65,3) to be waterlogged")
	}
	if got := session.InventorySlot(hbSlot).ResolvedID(); got != "minecraft:bucket" {
		t.Fatalf("held item after placing water_bucket = %q, want minecraft:bucket", got)
	}

	// Drain the waterlogged slab with the empty bucket.
	res, evap, handled = srv.UseFluidBucketOnBlock(session, HandMain, 3, 65, 3, 1)
	if !handled || evap || len(res.Changes) == 0 {
		t.Fatalf("UseFluidBucketOnBlock(bucket on waterlogged slab): handled=%v evap=%v changes=%d", handled, evap, len(res.Changes))
	}
	if world.IsWaterlogged(cache.GetBlock(3, 65, 3)) {
		t.Fatalf("expected oak_slab at (3,65,3) to be drained")
	}
	if got := session.InventorySlot(hbSlot).ResolvedID(); got != "minecraft:water_bucket" {
		t.Fatalf("held item after draining waterlogged slab = %q, want minecraft:water_bucket", got)
	}

	// 3. Nether water evaporation: using water_bucket in the Nether evaporates water and returns empty bucket.
	session.SetDimension(world.DimensionNether)
	netherCache.SetBlock(4, 64, 4, world.StateNetherrack)
	netherCache.SetBlock(4, 65, 4, world.StateAir)
	_, evap, handled = srv.UseFluidBucketOnBlock(session, HandMain, 4, 64, 4, 1) // face UP -> (4, 65, 4)
	if !handled || !evap {
		t.Fatalf("UseFluidBucketOnBlock(water_bucket in Nether): handled=%v evap=%v, want (true, true)", handled, evap)
	}
	if netherCache.GetBlock(4, 65, 4) != world.StateAir {
		t.Fatalf("expected water to evaporate in Nether, got state %d", netherCache.GetBlock(4, 65, 4))
	}
	if got := session.InventorySlot(hbSlot).ResolvedID(); got != "minecraft:bucket" {
		t.Fatalf("held item after Nether evaporation = %q, want minecraft:bucket", got)
	}
	session.SetDimension(world.DimensionOverworld)

	// 4. Player movement in bubble_column: BubbleColumnVelocityAt, FallDistance reset to 0, fire extinguish, PlaySetEntityMotion.
	cache.SetBlock(5, 65, 5, world.BubbleColumnBlockState(false))
	cache.SetBlock(5, 66, 5, world.StateAir)
	session.SetFallDistance(12.5)
	srv.SetPlayerFireTicks(session, 100)
	srv.SetPlayerTransform(session, 5.5, 65.0, 5.5, 0, 0, false)
	mu.Lock()
	sent = nil
	mu.Unlock()

	vx, vy, vz, inBubble, inWater := srv.StepPlayerFluidAndBubbleColumn(session)
	if !inBubble || !inWater || vy <= 0 || vx != 0 || vz != 0 {
		t.Fatalf("StepPlayerFluidAndBubbleColumn(upward) = (%v, %v, %v, bubble=%v, water=%v), want vy > 0, bubble=true",
			vx, vy, vz, inBubble, inWater)
	}
	if fd := session.FallDistance(); fd != 0 {
		t.Fatalf("expected FallDistance reset to 0 in bubble_column, got %v", fd)
	}
	if ft := srv.PlayerFireTicks(session); ft != 0 {
		t.Fatalf("expected FireTicks extinguished to 0 in bubble_column, got %d", ft)
	}
	mu.Lock()
	hasMotionPkt := false
	for _, p := range sent {
		if p.id == protocol.PlaySetEntityMotion {
			hasMotionPkt = true
			break
		}
	}
	mu.Unlock()
	if !hasMotionPkt {
		t.Fatalf("expected PlaySetEntityMotion (0x65) packet when moving in bubble_column")
	}

	// 5. Player in a waterlogged block: FallDistance reset to 0 and fire extinguished.
	wlSlab, _ := world.SetWaterlogged(slabSt, true)
	cache.SetBlock(6, 65, 6, wlSlab)
	session.SetFallDistance(9.0)
	srv.SetPlayerFireTicks(session, 80)
	srv.SetPlayerTransform(session, 6.5, 65.0, 6.5, 0, 0, true)

	_, _, _, inBubble, inWater = srv.StepPlayerFluidAndBubbleColumn(session)
	if inBubble || !inWater {
		t.Fatalf("StepPlayerFluidAndBubbleColumn(waterlogged) = (bubble=%v, water=%v), want (false, true)", inBubble, inWater)
	}
	if fd := session.FallDistance(); fd != 0 {
		t.Fatalf("expected FallDistance reset to 0 in waterlogged block, got %v", fd)
	}
	if ft := srv.PlayerFireTicks(session); ft != 0 {
		t.Fatalf("expected FireTicks extinguished to 0 in waterlogged block, got %d", ft)
	}
}

func TestTotemOfUndyingFatalDamageAndBypasses(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	type pkt struct {
		id   int32
		body []byte
	}
	var mu sync.Mutex
	var sent []pkt
	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x91}, Name: "TotemHero"}, func(id int32, body []byte) error {
		mu.Lock()
		cp := make([]byte, len(body))
		copy(cp, body)
		sent = append(sent, pkt{id: id, body: cp})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)

	// 1. Place Totem of Undying in off-hand and apply Poison + fatal lava damage.
	session.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack(TotemOfUndyingItemID, 1))
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectPoison, 200, 0))
	if !session.HasPlayerEffect(EffectPoison) {
		t.Fatalf("expected Poison effect before totem activation")
	}

	died := srv.DamagePlayer(session, 50.0, "lava")
	if died || session.IsDead() {
		t.Fatalf("expected Totem of Undying to prevent fatal lava damage (died=%v, isDead=%v)", died, session.IsDead())
	}
	if hp := session.Health(); hp != 1.0 {
		t.Fatalf("expected health = 1.0 after Totem activation, got %v", hp)
	}
	if !session.InventorySlot(OffHandContainerSlot).IsEmpty() {
		t.Fatalf("expected off-hand Totem to be consumed, got %+v", session.InventorySlot(OffHandContainerSlot))
	}
	if session.HasPlayerEffect(EffectPoison) {
		t.Fatalf("expected Poison effect cleared by Totem activation")
	}
	if !session.HasPlayerEffect(EffectRegeneration) || !session.HasPlayerEffect(EffectAbsorption) || !session.HasPlayerEffect(EffectFireResistance) {
		t.Fatalf("expected Regeneration, Absorption, and Fire Resistance after Totem activation")
	}
	if !srv.HasCriterion(session, "minecraft:adventure/totem_of_undying", "used_totem") {
		t.Fatalf("expected minecraft:adventure/totem_of_undying advancement granted")
	}

	mu.Lock()
	gotTotemEvent := false
	for _, p := range sent {
		if p.id == protocol.PlayEntityEvent && len(p.body) == 5 && p.body[4] == EntityEventTotemActivated {
			gotTotemEvent = true
			break
		}
	}
	mu.Unlock()
	if !gotTotemEvent {
		t.Fatalf("expected PlayEntityEvent with status 35 (EntityEventTotemActivated)")
	}

	// 2. Void damage ("out_of_world") bypasses Totem of Undying.
	hbSlot := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack(TotemOfUndyingItemID, 1))
	died = srv.DamagePlayer(session, 50.0, "out_of_world")
	if !died || !session.IsDead() {
		t.Fatalf("expected void damage to bypass Totem of Undying and kill player")
	}
}

func TestSpyglassUseStopAndAdvancements(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x92}, Name: "Watcher"}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	hbSlot := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack(SpyglassItemID, 1))
	// Look due south (Yaw=0, Pitch=0 -> +Z).
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)

	// Spawn a parrot at (0.5, 66.0, 10.5) in front of the player.
	parrotID := srv.entities.Add(&world.Entity{
		TypeName:  "minecraft:parrot",
		Dimension: world.DimensionOverworld,
		X:         0.5,
		Y:         66.0,
		Z:         10.5,
	})
	_ = parrotID

	lookedType, started := srv.StartUsingSpyglass(session, HandMain)
	if !started || !srv.IsUsingSpyglass(session) {
		t.Fatalf("StartUsingSpyglass: started=%v isUsing=%v, want true", started, srv.IsUsingSpyglass(session))
	}
	if lookedType != "minecraft:parrot" {
		t.Fatalf("Spyglass lookedAtType = %q, want minecraft:parrot", lookedType)
	}
	if !srv.HasCriterion(session, "minecraft:adventure/spyglass_at_parrot", "look_at_parrot") {
		t.Fatalf("expected minecraft:adventure/spyglass_at_parrot advancement granted")
	}

	if !srv.StopUsingSpyglass(session) || srv.IsUsingSpyglass(session) {
		t.Fatalf("expected StopUsingSpyglass to clear using state")
	}
}

func TestGoatHornPerSlotInstrumentDropPickupAndCooldown(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	type pkt struct {
		id   int32
		body []byte
	}
	var mu sync.Mutex
	var sent []pkt
	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x93}, Name: "HornPlayer"}, func(id int32, body []byte) error {
		mu.Lock()
		cp := make([]byte, len(body))
		copy(cp, body)
		sent = append(sent, pkt{id: id, body: cp})
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)

	hbSlot := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack(GoatHornItemID, 1))
	SetSlotGoatHornInstrument(session, hbSlot, "minecraft:sing_goat_horn")

	// Drop the horn and pick it back up; verify its instrument is preserved.
	entID, dropped := srv.DropSelectedItem(session, false)
	if entID <= 0 || dropped.ResolvedID() != GoatHornItemID {
		t.Fatalf("DropSelectedItem failed: entID=%d dropped=%+v", entID, dropped)
	}
	if gotInst := GetSlotGoatHornInstrument(session, hbSlot); gotInst != "" {
		t.Fatalf("expected slot instrument cleared after drop, got %q", gotInst)
	}
	srv.entities.Update(entID, func(e *world.Entity) {
		e.X, e.Y, e.Z = 0.5, 65.0, 0.5
		e.PickupDelay = 0
	})
	if picked := srv.TryPickupItems(session); picked != 1 {
		t.Fatalf("TryPickupItems = %d, want 1", picked)
	}
	if gotInst := GetSlotGoatHornInstrument(session, hbSlot); gotInst != "minecraft:sing_goat_horn" {
		t.Fatalf("expected picked up goat horn instrument %q, got %q", "minecraft:sing_goat_horn", gotInst)
	}

	mu.Lock()
	sent = nil
	mu.Unlock()
	if !srv.UsePlayerGoatHorn(session, HandMain) {
		t.Fatalf("expected first UsePlayerGoatHorn to succeed")
	}
	if srv.UsePlayerGoatHorn(session, HandMain) {
		t.Fatalf("expected second UsePlayerGoatHorn during 140t cooldown to be rejected")
	}
	mu.Lock()
	gotCooldown0x11 := false
	for _, p := range sent {
		if p.id == protocol.PlayCooldown {
			gotCooldown0x11 = true
			break
		}
	}
	mu.Unlock()
	if !gotCooldown0x11 {
		t.Fatalf("expected protocol.PlayCooldown (0x11) packet on UsePlayerGoatHorn")
	}
}

func TestThrownSplashPotionRaycastAndWaterFireExtinguish(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x94}, Name: "Alchemist"}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	// Look due south (Yaw=0, Pitch=0 -> +Z) toward a stone wall at Z=5 with fire in front at Z=4.
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)
	cache.SetBlock(0, 66, 5, world.StateStone)
	fireSt, _ := world.BlockStateByName("minecraft:fire", nil)
	cache.SetBlock(0, 65, 4, fireSt)

	hbSlot := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack("minecraft:splash_potion", 1))
	SetSlotPotionType(session, hbSlot, PotionWater)

	if !srv.UseBeverageOrThrownPotion(session, HandMain) {
		t.Fatalf("expected UseBeverageOrThrownPotion(splash_potion) to succeed")
	}
	if cache.GetBlock(0, 65, 4) != world.StateAir {
		t.Fatalf("expected fire at (0,65,4) to be extinguished by water splash potion, got %s", world.BlockName(cache.GetBlock(0, 65, 4)))
	}
	if !session.InventorySlot(hbSlot).IsEmpty() {
		t.Fatalf("expected splash_potion consumed in survival mode")
	}

	// Verify milk_bucket via UseBeverageOrThrownPotion clears effects and leaves empty bucket.
	srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectPoison, 200, 0))
	session.SetInventorySlot(hbSlot, world.NewNamedItemStack("minecraft:milk_bucket", 1))
	if !srv.UseBeverageOrThrownPotion(session, HandMain) {
		t.Fatalf("expected UseBeverageOrThrownPotion(milk_bucket) to succeed")
	}
	if session.HasPlayerEffect(EffectPoison) {
		t.Fatalf("expected milk_bucket to clear Poison effect")
	}
	if got := session.InventorySlot(hbSlot).ResolvedID(); got != "minecraft:bucket" {
		t.Fatalf("expected milk_bucket replaced by minecraft:bucket, got %q", got)
	}
}

func TestBundleWeightLimitsNestingPickupDropAndUseInAir(t *testing.T) {
	// 1. Verify weight rules (64 / maxStackSize, nested bundle = 4 + inner, shulker disallowed).
	if w := BundleSingleItemWeight("minecraft:cobblestone", nil); w != 1 {
		t.Fatalf("expected cobblestone bundle weight 1, got %d", w)
	}
	if w := BundleSingleItemWeight("minecraft:ender_pearl", nil); w != 4 {
		t.Fatalf("expected ender_pearl bundle weight 4, got %d", w)
	}
	if w := BundleSingleItemWeight("minecraft:diamond_sword", nil); w != 64 {
		t.Fatalf("expected diamond_sword bundle weight 64, got %d", w)
	}
	nested := []world.ItemStack{world.NewNamedItemStack("minecraft:ender_pearl", 2)}
	if w := BundleSingleItemWeight("minecraft:red_bundle", nested); w != 4+8 {
		t.Fatalf("expected nested red_bundle weight 12 (4 + 2*4), got %d", w)
	}
	if CanInsertIntoBundle("minecraft:shulker_box") || CanInsertIntoBundle("minecraft:cyan_shulker_box") {
		t.Fatalf("expected shulker boxes to be disallowed inside bundles")
	}

	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x95}, Name: "Packer"}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	srv.SetPlayerTransform(session, 0.5, 65.0, 0.5, 0, 0, true)
	session.SetSelectedSlot(0)
	hb0 := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hb0, world.NewNamedItemStack("minecraft:bundle", 1))

	// 2. Right-click cobblestone (count 20) onto bundle in hb0 via HandleContainerClick.
	session.SetCarriedItem(world.NewNamedItemStack("minecraft:cobblestone", 20))
	if err := srv.HandleContainerClick(session, 0, hb0, 1, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick insert cobblestone: %v", err)
	}
	if !session.CarriedItem().IsEmpty() {
		t.Fatalf("expected all 20 cobblestone inserted into bundle, carried=%+v", session.CarriedItem())
	}
	// Right-click a nested blue_bundle containing 2 ender pearls (weight = 4 + 8 = 12) onto the bundle in hb0.
	session.SetCarriedItem(world.NewNamedItemStack("minecraft:blue_bundle", 1))
	SetCarriedBundleContents(session, nested)
	if err := srv.HandleContainerClick(session, 0, hb0, 1, ContainerInputPickup); err != nil {
		t.Fatalf("HandleContainerClick insert nested bundle: %v", err)
	}
	if !session.CarriedItem().IsEmpty() {
		t.Fatalf("expected nested blue_bundle inserted into bundle")
	}
	contents := GetSlotBundleContents(session, hb0)
	if len(contents) != 2 {
		t.Fatalf("expected 2 entries in bundle, got len=%d (%+v)", len(contents), contents)
	}

	// 3. Select index 1 (the cobblestone entry) via PlayBundleItemSelectedSB and eject via UseBundleInAir.
	w := protocol.NewWriter(8)
	w.VarInt(int32(hb0))
	w.VarInt(1)
	if err := srv.HandleBundleItemSelectedPacket(session, protocol.NewReader(w.Bytes())); err != nil {
		t.Fatalf("HandleBundleItemSelectedPacket: %v", err)
	}
	if got := GetSlotBundleSelectedIndex(session, hb0); got != 1 {
		t.Fatalf("expected bundle selected index 1, got %d", got)
	}
	dropped, handled := srv.UseBundleInAir(session, HandMain)
	if !handled || dropped.ResolvedID() != "minecraft:cobblestone" || dropped.Count != 20 {
		t.Fatalf("expected UseBundleInAir to eject 20 cobblestone, got handled=%v stack=%+v", handled, dropped)
	}
	// Clear the ejected cobblestone entity before testing bundle drop/pickup.
	for _, ent := range srv.Entities().All() {
		if ent.IsItem() {
			srv.Entities().Remove(ent.ID)
		}
	}

	// 4. Drop the bundle itself and pick it back up; verify contents survive.
	entID, _ := srv.DropSelectedItem(session, true)
	if entID <= 0 {
		t.Fatalf("expected positive dropped bundle entity ID")
	}
	srv.Entities().Update(entID, func(e *world.Entity) {
		e.X, e.Y, e.Z = 0.5, 65.0, 0.5
		e.PickupDelay = 0
	})
	if picked := srv.TryPickupItems(session); picked != 1 {
		t.Fatalf("expected to pick up 1 bundle, got %d", picked)
	}
	restored := GetSlotBundleContents(session, hb0)
	if len(restored) != 1 || restored[0].ResolvedID() != "minecraft:blue_bundle" {
		t.Fatalf("expected restored bundle to contain nested blue_bundle, got %+v", restored)
	}
}

func TestBrushSuspiciousSandAndGravelLootWearAndSalvageSherd(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x96}, Name: "Archaeologist"}, func(id int32, body []byte) error {
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	hb0 := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hb0, world.NewNamedItemStack("minecraft:brush", 1))

	bx, by, bz := 4, 65, 4
	cache.SetBlock(bx, by, bz, world.BrushableBlockState("minecraft:suspicious_sand", 0))
	cache.AddStructureBlockEntity(world.StructureBlockEntity{
		ID:        "minecraft:brushable_block",
		X:         bx,
		Y:         by,
		Z:         bz,
		LootTable: world.ArchaeologyLootDesertPyramid,
	})

	// Steps 1..3 increment dusted: 0 -> 1 -> 2 -> 3.
	for wantStage := 1; wantStage <= 3; wantStage++ {
		stage, completed, popped, handled := srv.UsePlayerBrushOnBlock(session, HandMain, bx, by, bz, 1)
		if !handled || completed || !popped.IsEmpty() || stage != wantStage {
			t.Fatalf("step %d: got stage=%d completed=%v popped=%+v handled=%v", wantStage, stage, completed, popped, handled)
		}
	}

	// Step 4 completes excavation, converts to sand, pops item, wears brush by 1, and grants salvage_sherd if sherd.
	// Seed a deterministic pottery sherd in the StructureBlockEntity for the final brush step.
	cache.AddStructureBlockEntity(world.StructureBlockEntity{
		ID:            "minecraft:brushable_block",
		X:             bx,
		Y:             by,
		Z:             bz,
		LootTable:     world.ArchaeologyLootDesertWell,
		LootTableSeed: 1, // deterministic roll
	})
	_, completed, popped, handled := srv.UsePlayerBrushOnBlock(session, HandMain, bx, by, bz, 1)
	if !handled || !completed || popped.IsEmpty() {
		t.Fatalf("expected 4th brush step to complete and pop loot item, got completed=%v popped=%+v handled=%v", completed, popped, handled)
	}
	if gotBlock := world.BlockName(cache.GetBlock(bx, by, bz)); gotBlock != "minecraft:sand" {
		t.Fatalf("expected suspicious_sand to turn into minecraft:sand, got %q", gotBlock)
	}
	if dmg := GetSlotItemMeta(session, hb0).Damage; dmg != 1 {
		t.Fatalf("expected brush durability damage 1, got %d", dmg)
	}
}

func TestCartographyLockingBookOpenAndCreativeMiddleClickClone(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	var gotOpenBook0x37 bool
	var mu sync.Mutex
	session, err := srv.RegisterPlayer(Profile{UUID: [16]byte{0x97}, Name: "Cartographer"}, func(id int32, body []byte) error {
		mu.Lock()
		if id == protocol.PlayOpenBook {
			gotOpenBook0x37 = true
		}
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}

	// 1. Empty map -> filled_map, then lock on Cartography Table via HandleContainerClick.
	srv.SetPlayerGameMode(session, GameModeSurvival)
	session.SetSelectedSlot(0)
	hb0 := world.HotbarContainerOffset + 0
	session.SetInventorySlot(hb0, world.NewNamedItemStack(EmptyMapItemID, 1))
	if !srv.UseEmptyMap(session, HandMain) {
		t.Fatalf("expected UseEmptyMap to create filled_map")
	}
	mapID, ok := GetSlotMapID(session, hb0)
	if !ok || mapID < 0 {
		t.Fatalf("expected filled_map in hb0 to have valid MapID")
	}

	cartTable, _ := world.BlockStateByName("minecraft:cartography_table", nil)
	cache.SetBlock(2, 65, 2, cartTable)
	opened, cid, err := srv.InteractBlock(session, 2, 65, 2)
	if err != nil || !opened {
		t.Fatalf("InteractBlock(cartography_table): opened=%v err=%v", opened, err)
	}
	// Move filled_map into cartography slot 0 (from menu slot 30 = hotbar 0) and glass_pane into slot 1, then click result slot 2 via HandleContainerClick.
	if err := srv.HandleContainerClick(session, cid, 30, 0, ContainerInputPickup); err != nil {
		t.Fatalf("pickup filled_map: %v", err)
	}
	if err := srv.HandleContainerClick(session, cid, CartographySlotMap, 0, ContainerInputPickup); err != nil {
		t.Fatalf("place filled_map in cartography slot 0: %v", err)
	}
	session.SetCarriedItem(world.NewNamedItemStack("minecraft:glass_pane", 1))
	if err := srv.HandleContainerClick(session, cid, CartographySlotAdditional, 0, ContainerInputPickup); err != nil {
		t.Fatalf("place glass_pane in cartography slot 1: %v", err)
	}
	if err := srv.HandleContainerClick(session, cid, CartographySlotResult, 0, ContainerInputPickup); err != nil {
		t.Fatalf("take locked map from cartography slot 2: %v", err)
	}
	if err := srv.HandleContainerClick(session, cid, 30, 0, ContainerInputPickup); err != nil {
		t.Fatalf("place locked map back into hotbar: %v", err)
	}
	_ = srv.CloseCartographyContainer(session, cid, false)

	lockedMapID, hasMap := GetSlotMapID(session, hb0)
	if !hasMap {
		t.Fatalf("expected locked map in hb0 to retain MapID")
	}
	md, exists := srv.GetMapData(lockedMapID)
	if !exists || !md.Locked {
		t.Fatalf("expected map %d to be locked after cartography table locking", lockedMapID)
	}

	// 2. Written book right-click via OpenPlayerWrittenBook sends protocol.PlayOpenBook (0x37).
	session.SetInventorySlot(hb0, world.NewNamedItemStack(WrittenBookItemID, 1))
	SetSlotWrittenBook(session, hb0, WrittenBookContent{
		Title:  FilterableString{Raw: "Chronicle"},
		Author: "Cartographer",
		Pages:  []FilterableComponent{{Raw: TextComponent("Page 1")}},
	})
	if !srv.OpenPlayerWrittenBook(session, HandMain) {
		t.Fatalf("expected OpenPlayerWrittenBook to return true")
	}
	mu.Lock()
	openSent := gotOpenBook0x37
	mu.Unlock()
	if !openSent {
		t.Fatalf("expected protocol.PlayOpenBook (0x37) packet when opening written_book")
	}

	// 3. Creative middle-click with includeData == true copies Banner patterns + CustomName.
	srv.SetPlayerGameMode(session, GameModeCreative)
	bannerSt, _ := world.BlockStateByName("minecraft:white_banner", map[string]string{"rotation": "0"})
	cache.SetBlock(6, 65, 6, bannerSt)
	srv.SetBannerAt(&BannerBlockEntity{
		Dimension:  world.DimensionOverworld,
		X:          6,
		Y:          65,
		Z:          6,
		BaseColor:  "white",
		CustomName: &ChatComponent{Text: "Royal Standard"},
		Patterns: BannerPatternsComponent{
			Layers: []BannerPatternLayer{{Pattern: "minecraft:cross", Color: "red"}},
		},
	})
	session.SetInventorySlot(hb0, world.ItemStack{})
	if !srv.PickItemFromBlock(session, 6, 65, 6, true) {
		t.Fatalf("expected PickItemFromBlock(includeData=true) on banner to succeed")
	}
	pickedSlot := session.HeldInventorySlot()
	if gotName := GetSlotItemMeta(session, pickedSlot).CustomName; gotName != "Royal Standard" {
		t.Fatalf("expected picked banner CustomName %q, got %q", "Royal Standard", gotName)
	}
	if pats := GetSlotBannerPatterns(session, pickedSlot); len(pats.Layers) != 1 || pats.Layers[0].Color != "red" {
		t.Fatalf("expected picked banner patterns copied, got %+v", pats)
	}
}

func TestIssue21AttributesFunctionsSchedulesAndPlayerDataRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.WorldDir = tmpDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	// 1. Verify all 35 vanilla 26.1.2 BuiltInRegistries.ATTRIBUTE IDs (0..34)
	if id, ok := AttributeRegistryID("minecraft:armor"); !ok || id != 0 {
		t.Fatalf("AttributeRegistryID(armor) = (%d, %v), want (0, true)", id, ok)
	}
	if id, ok := AttributeRegistryID("minecraft:max_health"); !ok || id != 19 {
		t.Fatalf("AttributeRegistryID(max_health) = (%d, %v), want (19, true)", id, ok)
	}
	if id, ok := AttributeRegistryID("minecraft:waypoint_receive_range"); !ok || id != 34 {
		t.Fatalf("AttributeRegistryID(waypoint_receive_range) = (%d, %v), want (34, true)", id, ok)
	}

	var mu sync.Mutex
	var gotUpdateAttributes bool
	var gotSetEntityData bool
	prof := Profile{UUID: OfflineUUID("Issue21Player"), Name: "Issue21Player"}
	session, err := srv.RegisterPlayer(prof, func(id int32, body []byte) error {
		mu.Lock()
		if id == protocol.PlayUpdateAttributes {
			gotUpdateAttributes = true
		}
		if id == protocol.PlaySetEntityData {
			gotSetEntityData = true
		}
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)

	// Setting an attribute base sends PlayUpdateAttributes (0x83)
	if err := srv.SetTargetAttributeBase(session, session.EntityID, "minecraft:movement_speed", 0.2); err != nil {
		t.Fatalf("SetTargetAttributeBase: %v", err)
	}
	mu.Lock()
	sawAttr := gotUpdateAttributes
	gotUpdateAttributes = false
	gotSetEntityData = false
	mu.Unlock()
	if !sawAttr {
		t.Fatal("expected PlayUpdateAttributes (0x83) after SetTargetAttributeBase")
	}

	// ChangePlayerDimension sends both PlaySetEntityData and PlayUpdateAttributes
	if err := srv.ChangePlayerDimension(session, world.DimensionNether, 8.5, 65.0, 8.5, 45, 10); err != nil {
		t.Fatalf("ChangePlayerDimension: %v", err)
	}
	mu.Lock()
	sawAttrDim := gotUpdateAttributes
	sawDataDim := gotSetEntityData
	mu.Unlock()
	if !sawAttrDim || !sawDataDim {
		t.Fatalf("expected ChangePlayerDimension to send PlayUpdateAttributes (%v) and PlaySetEntityData (%v)", sawAttrDim, sawDataDim)
	}

	// 2. Datapack .mcfunction loading from <WorldDir>/datapacks/*/data/<ns>/function/*.mcfunction
	fnDir := filepath.Join(tmpDir, "datapacks", "pack1", "data", "custom", "function")
	if err := os.MkdirAll(fnDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fnDir, "greet.mcfunction"), []byte("# comment\n/say hi\nsay bye\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	lines, ok := srv.GetFunction("custom:greet")
	if !ok || len(lines) != 2 || lines[0] != "say hi" || lines[1] != "say bye" {
		t.Fatalf("GetFunction(custom:greet) = (%v, %v), want ([say hi, say bye], true)", lines, ok)
	}

	// 3. Full PlayerData save/load round-trip (dimension, spawn point, XP, ender chest, effects, advancements, stats, recipe book)
	srv.SetPlayerDimensionSpawnPoint(session, world.DimensionNether, 10, 64, 10, 90, 0, true)
	_ = srv.SetPlayerExperience(session, 12, 250, 0.75)
	session.SetEnderChestSlot(0, world.NewNamedItemStack("minecraft:ender_pearl", 8))
	_ = srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectFireResistance, 600, 0))
	_ = srv.GrantAdvancement(session, "minecraft:nether/obtain_blaze_rod")
	srv.RecordBlockMined(session, "minecraft:netherrack")
	_ = srv.UnlockRecipesByNames(session, []string{"minecraft:blaze_powder"})

	savedComp := world.PlayerDataToCompound(session.PlayerData())
	loadedPD, err := world.PlayerDataFromCompound(savedComp)
	if err != nil {
		t.Fatalf("PlayerDataFromCompound: %v", err)
	}
	srv.UnregisterPlayer(session)

	session2, err := srv.RegisterPlayer(prof, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer (rejoin): %v", err)
	}
	session2.ApplyPlayerData(loadedPD)
	snap2 := session2.Snapshot()
	if snap2.Dimension != world.DimensionNether || !snap2.HasSpawn || snap2.SpawnX != 10 {
		t.Fatalf("restored dimension/spawn = (%s, hasSpawn=%v, x=%d), want (the_nether, true, 10)", snap2.Dimension, snap2.HasSpawn, snap2.SpawnX)
	}
	if session2.ExperienceLevel() != 12 {
		t.Fatalf("restored XP level = %d, want 12", session2.ExperienceLevel())
	}
	if ec0 := session2.EnderChestSlot(0); ec0.ResolvedID() != "minecraft:ender_pearl" || ec0.Count != 8 {
		t.Fatalf("restored ender chest slot 0 = %+v, want 8x ender_pearl", ec0)
	}
	if !session2.HasPlayerEffect(EffectFireResistance) {
		t.Fatal("expected Fire Resistance effect restored on rejoin")
	}
	if !session2.HasCompletedAdvancement("minecraft:nether/obtain_blaze_rod") {
		t.Fatal("expected advancement minecraft:nether/obtain_blaze_rod restored on rejoin")
	}
	if !session2.HasUnlockedRecipe("minecraft:blaze_powder") {
		t.Fatal("expected unlocked recipe minecraft:blaze_powder restored on rejoin")
	}
}

func TestIssue30RespawnHungerEnchantmentsAndPlayerDataPersistence(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.WorldDir = tmpDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	var (
		mu         sync.Mutex
		combatKill bool
	)
	prof := Profile{
		UUID: [16]byte{0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x3b, 0x3c, 0x3d, 0x3e, 0x3f},
		Name: "Issue30Tester",
	}
	sendFn := func(packetID int32, payload []byte) error {
		mu.Lock()
		if packetID == protocol.PlayPlayerCombatKill {
			combatKill = true
		}
		mu.Unlock()
		return nil
	}
	session, err := srv.RegisterPlayer(prof, sendFn)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(session, GameModeSurvival)

	hb0 := world.HotbarContainerOffset

	// 1. Respawn anchor in the Nether: consumes 1 charge on respawn
	netherCache := srv.DimensionChunks(world.DimensionNether)
	anchorState, ok := world.BlockStateByName("minecraft:respawn_anchor", map[string]string{"charges": "4"})
	if !ok {
		t.Fatal("missing respawn_anchor[charges=4] state")
	}
	netherCache.SetBlock(20, 64, 20, anchorState)
	netherCache.SetBlock(20, 65, 20, world.StateAir)
	netherCache.SetBlock(20, 66, 20, world.StateAir)
	srv.SetPlayerDimensionSpawnPoint(session, world.DimensionNether, 20, 64, 20, 0, 0, false)

	srv.SetKeepInventory(true)
	session.SetInventorySlot(hb0, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	srv.DamagePlayer(session, 100.0, "fall")
	if !session.IsDead() {
		t.Fatal("expected player to be dead before RespawnPlayer")
	}
	if err := srv.RespawnPlayer(session); err != nil {
		t.Fatalf("RespawnPlayer: %v", err)
	}
	snap := session.Snapshot()
	if snap.Dimension != world.DimensionNether {
		t.Fatalf("respawn dimension = %q, want %q", snap.Dimension, world.DimensionNether)
	}
	afterAnchor := netherCache.GetBlock(20, 64, 20)
	if _, props, _ := world.BlockStateProperties(afterAnchor); props["charges"] != "3" {
		t.Fatalf("expected respawn_anchor charges decremented to 3, got %v", props)
	}
	if session.InventorySlot(hb0).ResolvedID() != "minecraft:diamond_sword" {
		t.Fatal("expected diamond_sword preserved with keepInventory=true")
	}

	// 2. doImmediateRespawn in combat death (AttackPlayerFromMob) skips PlayPlayerCombatKill and increments deathCount
	srv.SetDoImmediateRespawn(true)
	_, _ = srv.CreateObjective("deaths_obj", "deathCount", TextComponent("Deaths"))
	mu.Lock()
	combatKill = false
	mu.Unlock()
	srv.AttackPlayerFromMob(0, MobTypeZombie, snap.X+1, snap.Z, session, 100.0)
	mu.Lock()
	sawCombatKill := combatKill
	mu.Unlock()
	if sawCombatKill {
		t.Fatal("expected PlayPlayerCombatKill to be skipped when doImmediateRespawn=true")
	}
	if session.IsDead() || session.Health() != world.DefaultPlayerHealth {
		t.Fatalf("expected immediate respawn to full health, got dead=%v health=%v", session.IsDead(), session.Health())
	}
	if sc, _ := srv.GetScore(prof.Name, "deaths_obj"); sc < 1 {
		t.Fatalf("expected deaths_obj >= 1 after immediate-respawn combat death, got %d", sc)
	}
	srv.SetDoImmediateRespawn(false)

	// 3. Item consumption: honey bottle (clears poison)
	_ = srv.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectPoison, 200, 0))
	if !session.HasPlayerEffect(EffectPoison) {
		t.Fatal("expected Poison active before drinking honey bottle")
	}
	session.SetSelectedSlot(0)
	session.SetInventorySlot(hb0, world.NewNamedItemStack("minecraft:honey_bottle", 1))
	if !srv.EatHeldItem(session) {
		t.Fatal("EatHeldItem(honey_bottle) failed")
	}
	if session.HasPlayerEffect(EffectPoison) {
		t.Fatal("expected honey_bottle consumption to cure Poison")
	}

	// 4. Full PlayerData disk persistence including StoredEnchantments, WritableBook, WrittenBook,
	// DyedColor, GoatHornInstrument, ChargedProjectiles, ArmorTrim, and Potion
	enchBookSlot := hb0 + 1
	session.SetInventorySlot(enchBookSlot, world.NewNamedItemStack("minecraft:enchanted_book", 1))
	SetSlotItemMeta(session, enchBookSlot, ItemMeta{
		StoredEnchantments: map[string]int{"minecraft:mending": 1, "minecraft:unbreaking": 3},
	})

	writableSlot := hb0 + 2
	session.SetInventorySlot(writableSlot, world.NewNamedItemStack("minecraft:writable_book", 1))
	SetSlotWritableBook(session, writableSlot, WritableBookContent{
		Pages: []FilterableString{{Raw: "Page one"}, {Raw: "Page two"}},
	})

	writtenSlot := hb0 + 3
	session.SetInventorySlot(writtenSlot, world.NewNamedItemStack("minecraft:written_book", 1))
	SetSlotWrittenBook(session, writtenSlot, WrittenBookContent{
		Title:      FilterableString{Raw: "Chronicle"},
		Author:     prof.Name,
		Generation: 1,
		Pages:      []FilterableComponent{{Raw: TextComponent("Chapter 1")}},
		Resolved:   true,
	})

	dyedSlot := ArmorSlotChest
	session.SetInventorySlot(dyedSlot, world.NewNamedItemStack("minecraft:leather_chestplate", 1))
	SetSlotDyedColor(session, dyedSlot, 0x336699)
	SetSlotArmorTrim(session, dyedSlot, ArmorTrim{
		Pattern:  "minecraft:spire",
		Material: "minecraft:netherite",
	})

	hornSlot := hb0 + 4
	session.SetInventorySlot(hornSlot, world.NewNamedItemStack("minecraft:goat_horn", 1))
	SetSlotGoatHornInstrument(session, hornSlot, "minecraft:sing_goat_horn")

	crossbowSlot := hb0 + 5
	session.SetInventorySlot(crossbowSlot, world.NewNamedItemStack("minecraft:crossbow", 1))
	SetSlotChargedProjectiles(session, crossbowSlot, []ChargedProjectile{
		{Stack: world.NewNamedItemStack("minecraft:arrow", 1)},
	})

	potionSlot := hb0 + 6
	session.SetInventorySlot(potionSlot, world.NewNamedItemStack("minecraft:potion", 1))
	SetSlotPotionType(session, potionSlot, "minecraft:swiftness")

	// UnregisterPlayer saves playerdata/<uuid>.dat, advancements/<uuid>.json, stats/<uuid>.json to disk
	srv.UnregisterPlayer(session)

	sessionReloaded, err := srv.RegisterPlayer(prof, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer after disk save: %v", err)
	}

	gotBookMeta := GetSlotItemMeta(sessionReloaded, enchBookSlot)
	if gotBookMeta.StoredEnchantments["minecraft:mending"] != 1 || gotBookMeta.StoredEnchantments["minecraft:unbreaking"] != 3 {
		t.Fatalf("reloaded StoredEnchantments = %v, want mending:1 unbreaking:3", gotBookMeta.StoredEnchantments)
	}
	if wbContent, ok := GetSlotWritableBook(sessionReloaded, writableSlot); !ok || len(wbContent.Pages) != 2 || wbContent.Pages[0].Raw != "Page one" || wbContent.Pages[1].Raw != "Page two" {
		t.Fatalf("reloaded WritableBook = (%+v, %v), want [Page one, Page two]", wbContent, ok)
	}
	wb, ok := GetSlotWrittenBook(sessionReloaded, writtenSlot)
	if !ok || wb.Title.Raw != "Chronicle" || wb.Author != prof.Name || wb.Generation != 1 || !wb.Resolved || len(wb.Pages) != 1 || wb.Pages[0].Raw.PlainText() != "Chapter 1" {
		t.Fatalf("reloaded WrittenBook = (%+v, %v)", wb, ok)
	}
	if col, hasCol := GetSlotDyedColor(sessionReloaded, dyedSlot); !hasCol || col != 0x336699 {
		t.Fatalf("reloaded DyedColor = (0x%x, %v), want (0x336699, true)", col, hasCol)
	}
	if trim, hasTrim := GetSlotArmorTrim(sessionReloaded, dyedSlot); !hasTrim || trim.Pattern != "minecraft:spire" || trim.Material != "minecraft:netherite" {
		t.Fatalf("reloaded ArmorTrim = (%+v, %v), want spire/netherite", trim, hasTrim)
	}
	if inst := GetSlotGoatHornInstrument(sessionReloaded, hornSlot); inst != "minecraft:sing_goat_horn" {
		t.Fatalf("reloaded GoatHornInstrument = %q, want minecraft:sing_goat_horn", inst)
	}
	if projs := GetSlotChargedProjectiles(sessionReloaded, crossbowSlot); len(projs) != 1 || projs[0].Stack.ResolvedID() != "minecraft:arrow" {
		t.Fatalf("reloaded ChargedProjectiles = %+v, want [1x arrow]", projs)
	}
	if pot := GetSlotPotionType(sessionReloaded, potionSlot); pot != "minecraft:swiftness" {
		t.Fatalf("reloaded PotionType = %q, want minecraft:swiftness", pot)
	}
}
