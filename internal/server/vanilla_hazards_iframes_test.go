package server

import (
	"math"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

type hazardPacket struct {
	id   int32
	body []byte
}

type hazardPacketLog struct {
	mu   sync.Mutex
	pkts []hazardPacket
}

func (l *hazardPacketLog) send(id int32, body []byte) error {
	l.mu.Lock()
	cp := make([]byte, len(body))
	copy(cp, body)
	l.pkts = append(l.pkts, hazardPacket{id: id, body: cp})
	l.mu.Unlock()
	return nil
}

func (l *hazardPacketLog) reset() {
	l.mu.Lock()
	l.pkts = nil
	l.mu.Unlock()
}

func (l *hazardPacketLog) snapshot() []hazardPacket {
	l.mu.Lock()
	out := make([]hazardPacket, len(l.pkts))
	copy(out, l.pkts)
	l.mu.Unlock()
	return out
}

func (l *hazardPacketLog) count(id int32) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, p := range l.pkts {
		if p.id == id {
			n++
		}
	}
	return n
}

func newHazardTestServerAndPlayer(t *testing.T, name string) (*Server, *PlayerSession, *hazardPacketLog) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(srv.Close)
	srv.SetDifficulty(DifficultyNormal)
	log := &hazardPacketLog{}
	sess, err := srv.RegisterPlayer(Profile{
		UUID: OfflineUUID(name),
		Name: name,
	}, log.send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	t.Cleanup(func() { srv.UnregisterPlayer(sess) })
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 8.5, feetY, 8.5, 0, 0, true)
	log.reset()
	return srv, sess, log
}

func mustHazardBlockState(t *testing.T, name string, props map[string]string) uint16 {
	t.Helper()
	st, ok := world.BlockStateByName(name, props)
	if !ok {
		t.Fatalf("BlockStateByName(%q, %v) not found", name, props)
	}
	return st
}

func TestPlayerHurtInvulnerabilityFrames(t *testing.T) {
	srv, sess, log := newHazardTestServerAndPlayer(t, "IFrameHero")
	srv.SetNaturalRegeneration(false)

	// 1. First hit deals full 4.0 damage and starts 20-tick invulnerability window (10-tick immunity half-period).
	if died := srv.DamagePlayer(sess, 4.0, "mob_attack"); died {
		t.Fatal("unexpected death on 4.0 damage")
	}
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("health after hit 1 = %v, want 16.0", hp)
	}
	if inv := sess.InvulnerableTicks(); inv != 20 {
		t.Fatalf("InvulnerableTicks after hit 1 = %d, want 20", inv)
	}
	if lh := sess.LastHurtDamage(); lh != 4.0 {
		t.Fatalf("LastHurtDamage after hit 1 = %v, want 4.0", lh)
	}
	log.reset()

	// 2. Equal or weaker hit during i-frames (> 10) is completely rejected with zero packets/damage.
	srv.DamagePlayer(sess, 4.0, "cactus")
	srv.DamagePlayer(sess, 2.0, "in_fire")
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("health after blocked hits = %v, want 16.0", hp)
	}
	if got := log.count(protocol.PlayHurtAnimation); got != 0 {
		t.Fatalf("hurt animations during i-frames = %d, want 0", got)
	}

	// 3. Strictly stronger hit (7.0 > 4.0) during i-frames deals ONLY delta (3.0) and updates lastHurt to 7.0.
	srv.DamagePlayer(sess, 7.0, "lava")
	if hp := sess.Health(); hp != 13.0 {
		t.Fatalf("health after stronger delta hit = %v, want 13.0", hp)
	}
	if lh := sess.LastHurtDamage(); lh != 7.0 {
		t.Fatalf("LastHurtDamage after delta hit = %v, want 7.0", lh)
	}

	// 4. Running BOTH TickAllPlayersHunger and TickAllPlayersEnvironment in the same server tick
	// decrements invulnerableTicks ONLY ONCE per tick (no double-decrement).
	for i := 0; i < 9; i++ {
		srv.TickAllPlayersHunger()
		srv.TickAllPlayersEnvironment()
	}
	if inv := sess.InvulnerableTicks(); inv != 11 {
		t.Fatalf("InvulnerableTicks after 9 paired ticks = %d, want 11", inv)
	}
	// Still immune on tick 9 (inv == 11 > 10).
	srv.DamagePlayer(sess, 2.0, "cactus")
	if hp := sess.Health(); hp != 13.0 {
		t.Fatalf("health on tick 9 (inv=11) = %v, want 13.0", hp)
	}

	// 10th tick drops invulnerableTicks from 11 -> 10 (immunity ends).
	srv.TickAllPlayersHunger()
	srv.TickAllPlayersEnvironment()
	if inv := sess.InvulnerableTicks(); inv != 10 {
		t.Fatalf("InvulnerableTicks after 10 paired ticks = %d, want 10", inv)
	}
	srv.DamagePlayer(sess, 2.0, "cactus")
	if hp := sess.Health(); hp != 11.0 {
		t.Fatalf("health after 10 ticks + 2.0 hit = %v, want 11.0", hp)
	}
	if inv := sess.InvulnerableTicks(); inv != 20 {
		t.Fatalf("InvulnerableTicks after new hit = %d, want 20", inv)
	}

	// 5. Bypass sources (out_of_world, generic_kill) bypass i-frames immediately.
	srv.DamagePlayer(sess, 4.0, "out_of_world")
	if hp := sess.Health(); hp != 7.0 {
		t.Fatalf("health after out_of_world during i-frames = %v, want 7.0", hp)
	}
	if died := srv.DamagePlayer(sess, 1.0, "generic_kill"); !died || !sess.IsDead() {
		t.Fatalf("expected generic_kill to bypass i-frames and kill player (died=%v, isDead=%v)", died, sess.IsDead())
	}

	// 6. Respawn resets invulnerability frames so player can be hit cleanly after respawn.
	if err := srv.RespawnPlayer(sess); err != nil {
		t.Fatalf("RespawnPlayer: %v", err)
	}
	if inv := sess.InvulnerableTicks(); inv != 0 {
		t.Fatalf("InvulnerableTicks after RespawnPlayer = %d, want 0", inv)
	}
	srv.DamagePlayer(sess, 3.0, "mob_attack")
	if hp := sess.Health(); hp != 17.0 {
		t.Fatalf("health after post-respawn hit = %v, want 17.0", hp)
	}
}

func TestEnvironmentDrowningAndRespiration(t *testing.T) {
	srv, sess, log := newHazardTestServerAndPlayer(t, "Diver")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	// Submerge feet and eyes in water.
	cache.SetBlock(8, baseY, 8, world.StateWater)
	cache.SetBlock(8, baseY+1, 8, world.StateWater)
	srv.SetPlayerTransform(sess, 8.5, float64(baseY), 8.5, 0, 0, false)
	log.reset()

	// Tick 1: AirSupply drops 300 -> 299 and syncs DATA_AIR_SUPPLY_ID via PlaySetEntityData.
	srv.TickAllPlayersEnvironment()
	if air := sess.AirSupply(); air != 299 {
		t.Fatalf("AirSupply after 1 underwater tick = %d, want 299", air)
	}
	foundAirPkt := false
	for _, p := range log.snapshot() {
		if p.id == protocol.PlaySetEntityData {
			eid, airVal, ok, err := DecodeEntityAirSupplyDataPacket(protocol.NewReader(p.body))
			if err == nil && ok && eid == sess.EntityID && airVal == 299 {
				foundAirPkt = true
				break
			}
		}
	}
	if !foundAirPkt {
		t.Fatal("expected PlaySetEntityData packet syncing DATA_AIR_SUPPLY_ID = 299")
	}

	// Set AirSupply to -19: next tick reaches -20 -> resets to 0 and deals 2.0 drown damage!
	sess.SetAirSupply(-19)
	srv.TickAllPlayersEnvironment()
	if air := sess.AirSupply(); air != 0 {
		t.Fatalf("AirSupply after drowning hit = %d, want 0", air)
	}
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("health after drowning hit = %v, want 18.0", hp)
	}

	// Respiration III helmet slows air loss to 1/4 rate (only 3 air lost over 12 ticks).
	sess.SetAirSupply(200)
	sess.SetInventorySlot(ArmorSlotHead, world.NewNamedItemStack("minecraft:diamond_helmet", 1))
	SetSlotItemMeta(sess, ArmorSlotHead, ItemMeta{
		Enchantments: map[string]int{EnchantRespiration: 3},
	})
	for i := 0; i < 12; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if air := sess.AirSupply(); air != 197 {
		t.Fatalf("AirSupply with Respiration III after 12 ticks = %d, want 197", air)
	}

	// Water Breathing prevents air loss underwater.
	sess.SetInventorySlot(ArmorSlotHead, world.ItemStack{})
	srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectWaterBreathing, 200, 0))
	airBeforeWB := sess.AirSupply()
	for i := 0; i < 10; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if air := sess.AirSupply(); air != airBeforeWB {
		t.Fatalf("AirSupply changed under Water Breathing: %d -> %d", airBeforeWB, air)
	}
	srv.ClearPlayerEffects(sess)

	// Entering bubble column restores +4 air/tick up to 300.
	cache.SetBlock(8, baseY+1, 8, world.BubbleColumnBlockState(false))
	sess.SetAirSupply(290)
	log.reset()
	srv.TickAllPlayersEnvironment()
	if air := sess.AirSupply(); air != 294 {
		t.Fatalf("AirSupply after 1 tick in bubble column = %d, want 294", air)
	}
	for i := 0; i < 3; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if air := sess.AirSupply(); air != 300 {
		t.Fatalf("AirSupply after surfacing in bubble column = %d, want 300", air)
	}
}

func TestEnvironmentBurningOverTimeAndExtinguish(t *testing.T) {
	srv, sess, log := newHazardTestServerAndPlayer(t, "Pyro")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	// Ignite player for 40 ticks.
	srv.SetPlayerFireTicks(sess, 40)
	log.reset()

	// Tick 1: prevFT=40 (40%20==0) -> 1.0 on_fire damage, fireTicks->39, syncs EntitySharedFlagOnFire (0x01) ON!
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("health after burn tick 1 = %v, want 19.0", hp)
	}
	if ft := srv.PlayerFireTicks(sess); ft != 39 {
		t.Fatalf("PlayerFireTicks after tick 1 = %d, want 39", ft)
	}
	sawFireOn := false
	for _, p := range log.snapshot() {
		if p.id == protocol.PlaySetEntityData {
			eid, flags, _, err := DecodePlayerSharedFlagsAndPoseDataPacket(protocol.NewReader(p.body))
			if err == nil && eid == sess.EntityID && flags&EntitySharedFlagOnFire != 0 {
				sawFireOn = true
			}
		}
	}
	if !sawFireOn {
		t.Fatal("expected PlaySetEntityData with EntitySharedFlagOnFire set on ignite transition")
	}

	// TickCauldrons must NOT double-decrement PlayerFireTicks.
	srv.TickCauldrons(nil)
	if ft := srv.PlayerFireTicks(sess); ft != 39 {
		t.Fatalf("TickCauldrons unexpectedly decremented PlayerFireTicks to %d, want 39", ft)
	}

	// Next 19 ticks: no extra damage until tick 21 (prevFT=20).
	for i := 0; i < 19; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("health after 20 total ticks = %v, want 19.0", hp)
	}
	srv.TickAllPlayersEnvironment() // tick 21: prevFT=20 -> 1.0 damage, ft=19
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("health after 21 total ticks = %v, want 18.0", hp)
	}

	// Finish burning (19 more ticks -> ft=0) and verify EntitySharedFlagOnFire cleared!
	log.reset()
	for i := 0; i < 19; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if ft := srv.PlayerFireTicks(sess); ft != 0 {
		t.Fatalf("PlayerFireTicks after burnout = %d, want 0", ft)
	}
	sawFireOff := false
	for _, p := range log.snapshot() {
		if p.id == protocol.PlaySetEntityData {
			eid, flags, _, err := DecodePlayerSharedFlagsAndPoseDataPacket(protocol.NewReader(p.body))
			if err == nil && eid == sess.EntityID && flags&EntitySharedFlagOnFire == 0 {
				sawFireOff = true
			}
		}
	}
	if !sawFireOff {
		t.Fatal("expected PlaySetEntityData clearing EntitySharedFlagOnFire on extinguish transition")
	}

	// Rain extinguishes burning player under open sky immediately.
	srv.SetPlayerFireTicks(sess, 100)
	srv.SetWeather(WeatherRain, 6000)
	srv.TickAllPlayersEnvironment()
	if ft := srv.PlayerFireTicks(sess); ft != 0 {
		t.Fatalf("expected rain to extinguish PlayerFireTicks, got %d", ft)
	}
	srv.SetWeather(WeatherClear, 6000)

	// Fire Resistance exempts from on_fire damage while still ticking fire down.
	srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectFireResistance, 200, 0))
	srv.SetPlayerFireTicks(sess, 40)
	hpBefore := sess.Health()
	for i := 0; i < 25; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if sess.Health() != hpBefore {
		t.Fatalf("Fire Resistance player took on_fire damage: %v -> %v", hpBefore, sess.Health())
	}
	_ = cache
	_ = baseY
}

func TestEnvironmentLavaHazard(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "LavaDiver")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	cache.SetBlock(8, baseY, 8, world.StateLava)
	srv.SetPlayerTransform(sess, 8.5, float64(baseY), 8.5, 0, 0, false)
	sess.SetFallDistance(10.0)

	// Tick 1: deals 4.0 lava damage, sets fireTicks=300 (decremented to 299 on same tick), halves fallDistance.
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("health after lava tick 1 = %v, want 16.0", hp)
	}
	if fd := sess.FallDistance(); fd != 5.0 {
		t.Fatalf("FallDistance after lava tick 1 = %v, want 5.0", fd)
	}
	if ft := srv.PlayerFireTicks(sess); ft < 299 {
		t.Fatalf("PlayerFireTicks in lava = %d, want >= 299", ft)
	}

	// Ticks 2..10: hurt i-frames protect from lava spam!
	for i := 0; i < 9; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("health during lava i-frames (ticks 2..10) = %v, want 16.0", hp)
	}

	// Tick 11: i-frames expire, lava hits for another 4.0!
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 12.0 {
		t.Fatalf("health after lava tick 11 = %v, want 12.0", hp)
	}
}

func TestEnvironmentVoidDamage(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "VoidWalker")

	// Overworld dimMinY = -64 -> void threshold is -128.0.
	// Just above threshold (-128.0): no void damage.
	srv.SetPlayerTransform(sess, 8.5, -128.0, 8.5, 0, 0, false)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 20.0 {
		t.Fatalf("health at Y=-128.0 = %v, want 20.0", hp)
	}

	// Below threshold (-129.0) in CREATIVE mode: still takes 4.0 void damage every 10 ticks!
	_ = srv.SetPlayerGameMode(sess, GameModeCreative)
	srv.SetPlayerTransform(sess, 8.5, -129.0, 8.5, 0, 0, false)
	srv.TickAllPlayersEnvironment() // tick 1 -> hit (-4)
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("Creative player health after void tick 1 = %v, want 16.0", hp)
	}
	for i := 0; i < 9; i++ {
		srv.TickAllPlayersEnvironment() // ticks 2..10 -> cooldown
	}
	if hp := sess.Health(); hp != 16.0 {
		t.Fatalf("Creative player health during void 10-tick interval = %v, want 16.0", hp)
	}
	srv.TickAllPlayersEnvironment() // tick 11 -> hit (-4)
	if hp := sess.Health(); hp != 12.0 {
		t.Fatalf("Creative player health after void tick 11 = %v, want 12.0", hp)
	}

	// Spectator mode is exempt from void damage.
	_ = srv.SetPlayerGameMode(sess, GameModeSpectator)
	for i := 0; i < 20; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if hp := sess.Health(); hp != 12.0 {
		t.Fatalf("Spectator player took void damage: %v, want 12.0", hp)
	}

	// Nether dimMinY = 0 -> void threshold is -64.0 (Y=-65 triggers void damage).
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	sess.SetDimension(world.DimensionNether)
	srv.SetPlayerTransform(sess, 8.5, -65.0, 8.5, 0, 0, false)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 8.0 {
		t.Fatalf("Nether player health at Y=-65.0 = %v, want 8.0", hp)
	}
}

func TestEnvironmentSuffocation(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "Miner")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	// Non-suffocating blocks at head (glass, oak_leaves, oak_slab) -> 0 damage.
	for _, blk := range []uint16{
		mustHazardBlockState(t, "minecraft:glass", nil),
		mustHazardBlockState(t, "minecraft:oak_leaves", nil),
		mustHazardBlockState(t, "minecraft:oak_slab", map[string]string{"type": "bottom"}),
		mustHazardBlockState(t, "minecraft:oak_stairs", nil),
		mustHazardBlockState(t, "minecraft:tinted_glass", nil),
	} {
		cache.SetBlock(8, baseY+1, 8, blk)
		srv.TickAllPlayersEnvironment()
		if hp := sess.Health(); hp != 20.0 {
			t.Fatalf("non-suffocating block %s dealt damage: hp=%v", world.BlockName(blk), hp)
		}
	}

	// Full opaque solid block (stone) at head -> 1.0 in_wall damage, subject to i-frames.
	cache.SetBlock(8, baseY+1, 8, world.StateStone)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("health after stone suffocation tick 1 = %v, want 19.0", hp)
	}
	for i := 0; i < 9; i++ {
		srv.TickAllPlayersEnvironment()
	}
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("health during suffocation i-frames = %v, want 19.0", hp)
	}
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("health after suffocation tick 11 = %v, want 18.0", hp)
	}
}

func TestEnvironmentMagmaCactusBerryAndWitherRose(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "HazardRunner")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	// 1. Magma block: deals 1.0 hot_floor when standing unsneaking, exempt when sneaking or Frost Walker boots.
	magma := mustHazardBlockState(t, "minecraft:magma_block", nil)
	cache.SetBlock(8, baseY-1, 8, magma)
	srv.SetPlayerTransform(sess, 8.5, float64(baseY), 8.5, 0, 0, true)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("health on magma_block = %v, want 19.0", hp)
	}
	// Clear i-frames and test sneaking exemption.
	sess.SetInvulnerableTicks(0)
	sess.SetSneaking(true)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("sneaking player took magma_block damage: hp=%v", hp)
	}
	sess.SetSneaking(false)
	// Frost Walker boots exemption.
	sess.SetInventorySlot(ArmorSlotFeet, world.NewNamedItemStack("minecraft:diamond_boots", 1))
	SetSlotItemMeta(sess, ArmorSlotFeet, ItemMeta{
		Enchantments: map[string]int{EnchantFrostWalker: 1},
	})
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 19.0 {
		t.Fatalf("Frost Walker boots player took magma_block damage: hp=%v", hp)
	}
	sess.SetInventorySlot(ArmorSlotFeet, world.ItemStack{})
	cache.SetBlock(8, baseY-1, 8, world.StateStone)

	// 2. Cactus: touching adjacent/overlapping cactus deals 1.0 cactus damage (subject to i-frames).
	cactus := mustHazardBlockState(t, "minecraft:cactus", map[string]string{"age": "0"})
	cache.SetBlock(9, baseY, 8, cactus)
	srv.SetPlayerTransform(sess, 8.72, float64(baseY), 8.5, 0, 0, true)
	sess.SetInvulnerableTicks(0)
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("health touching cactus = %v, want 18.0", hp)
	}
	// Blocked by i-frames on next tick.
	srv.TickAllPlayersEnvironment()
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("health during cactus i-frames = %v, want 18.0", hp)
	}
	cache.SetBlock(9, baseY, 8, world.StateAir)

	// 3. Sweet Berry Bush: age=0 safe; stationary safe; moving in age>=1 deals 1.0 damage.
	bush0 := mustHazardBlockState(t, "minecraft:sweet_berry_bush", map[string]string{"age": "0"})
	bush2 := mustHazardBlockState(t, "minecraft:sweet_berry_bush", map[string]string{"age": "2"})
	cache.SetBlock(12, baseY, 12, bush0)
	sess.SetInvulnerableTicks(0)
	srv.SetPlayerTransform(sess, 12.2, float64(baseY), 12.5, 0, 0, true)
	srv.TickAllPlayersEnvironment() // record pos
	srv.SetPlayerTransform(sess, 12.6, float64(baseY), 12.5, 0, 0, true)
	srv.TickAllPlayersEnvironment() // moved in age=0 -> 0 damage
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("age=0 sweet_berry_bush dealt damage: hp=%v", hp)
	}
	cache.SetBlock(12, baseY, 12, bush2)
	srv.TickAllPlayersEnvironment() // stationary in age=2 -> 0 damage
	if hp := sess.Health(); hp != 18.0 {
		t.Fatalf("stationary in sweet_berry_bush dealt damage: hp=%v", hp)
	}
	srv.SetPlayerTransform(sess, 12.8, float64(baseY), 12.5, 0, 0, true)
	srv.TickAllPlayersEnvironment() // moved in age=2 -> 1.0 damage
	if hp := sess.Health(); hp != 17.0 {
		t.Fatalf("moving in sweet_berry_bush[age=2] hp = %v, want 17.0", hp)
	}
	cache.SetBlock(12, baseY, 12, world.StateAir)

	// 4. Wither Rose: applies Wither I for 40 ticks on Survival, exempt on Creative.
	rose := mustHazardBlockState(t, "minecraft:wither_rose", nil)
	cache.SetBlock(14, baseY, 14, rose)
	srv.SetPlayerTransform(sess, 14.5, float64(baseY), 14.5, 0, 0, true)
	srv.TickAllPlayersEnvironment()
	eff, hasWither := sess.PlayerEffect(EffectWither)
	if !hasWither || eff.Amplifier != 0 || eff.Duration != 40 {
		t.Fatalf("Wither effect from wither_rose = (%+v, ok=%v), want Wither I duration=40", eff, hasWither)
	}
	srv.ClearPlayerEffects(sess)
	_ = srv.SetPlayerGameMode(sess, GameModeCreative)
	srv.TickAllPlayersEnvironment()
	if sess.HasPlayerEffect(EffectWither) {
		t.Fatal("Creative player should not receive Wither effect from wither_rose")
	}
}

func TestSwimmingStateAndMetadataSync(t *testing.T) {
	srv, sess, log := newHazardTestServerAndPlayer(t, "Swimmer")
	cache := srv.Chunks()
	baseY := world.FlatSurfaceY + 1

	cache.SetBlock(8, baseY, 8, world.StateWater)
	cache.SetBlock(8, baseY+1, 8, world.StateWater)
	srv.SetPlayerTransform(sess, 8.5, float64(baseY), 8.5, 0, 0, false)

	// Sprinting in water sets swimming state and broadcasts EntitySharedFlagSwimming + PoseSwimming.
	sess.SetSprinting(true)
	log.reset()
	_, _, _, _, inWater := srv.StepPlayerFluidAndBubbleColumn(sess)
	if !inWater || !sess.IsSwimming() {
		t.Fatalf("expected inWater=true and IsSwimming=true, got inWater=%v swimming=%v", inWater, sess.IsSwimming())
	}
	sawSwimOn := false
	for _, p := range log.snapshot() {
		if p.id == protocol.PlaySetEntityData {
			eid, flags, pose, err := DecodePlayerSharedFlagsAndPoseDataPacket(protocol.NewReader(p.body))
			if err == nil && eid == sess.EntityID && flags&EntitySharedFlagSwimming != 0 && pose == PoseSwimming {
				sawSwimOn = true
			}
		}
	}
	if !sawSwimOn {
		t.Fatal("expected PlaySetEntityData with EntitySharedFlagSwimming and PoseSwimming")
	}

	// Stopping sprint clears swimming state and restores PoseStanding.
	sess.SetSprinting(false)
	log.reset()
	srv.StepPlayerFluidAndBubbleColumn(sess)
	if sess.IsSwimming() {
		t.Fatal("expected IsSwimming=false after stopping sprint")
	}
	sawSwimOff := false
	for _, p := range log.snapshot() {
		if p.id == protocol.PlaySetEntityData {
			eid, flags, pose, err := DecodePlayerSharedFlagsAndPoseDataPacket(protocol.NewReader(p.body))
			if err == nil && eid == sess.EntityID && flags&EntitySharedFlagSwimming == 0 && pose == PoseStanding {
				sawSwimOff = true
			}
		}
	}
	if !sawSwimOff {
		t.Fatal("expected PlaySetEntityData clearing EntitySharedFlagSwimming and restoring PoseStanding")
	}

	// Start swimming again, then leave water -> clears swimming state.
	sess.SetSprinting(true)
	srv.StepPlayerFluidAndBubbleColumn(sess)
	if !sess.IsSwimming() {
		t.Fatal("expected IsSwimming=true when sprinting back in water")
	}
	srv.SetPlayerTransform(sess, 12.5, float64(baseY), 12.5, 0, 0, true)
	srv.StepPlayerFluidAndBubbleColumn(sess)
	if sess.IsSwimming() {
		t.Fatal("expected IsSwimming=false after leaving water")
	}
}

// TestEntityDataSerializers2612TableAndSwimmingPose pins the exact Minecraft
// Java 26.1.2 (protocol 775) EntityDataSerializers IDs so clientbound
// PlaySetEntityData packets (e.g. swimming Pose = serializer 20, NOT 21 =
// CAT_VARIANT) never trigger a client Network Protocol Error.
func TestEntityDataSerializers2612TableAndSwimmingPose(t *testing.T) {
	checks := []struct {
		name string
		got  int32
		want int32
	}{
		{"BYTE", EntityDataSerializerByte, 0},
		{"INT", EntityDataSerializerInt, 1},
		{"LONG", EntityDataSerializerLong, 2},
		{"FLOAT", EntityDataSerializerFloat, 3},
		{"OPTIONAL_COMPONENT", EntityDataSerializerOptComp, 6},
		{"ITEM_STACK", EntityDataSerializerItemStack, 7},
		{"BOOLEAN", EntityDataSerializerBool, 8},
		{"ROTATIONS", EntityDataSerializerRotations, 9},
		{"OPTIONAL_BLOCK_POS (dragon)", EntityDataSerializerOptBlockPos, 11},
		{"OPTIONAL_BLOCK_POS (creaking)", EntityDataSerializerOptionalBPos, 11},
		{"DIRECTION", EntityDataSerializerDirection, 12},
		{"OPTIONAL_LIVING_ENTITY_REFERENCE", EntityDataSerializerOptionalLivingEntityRef, 13},
		{"OPTIONAL_BLOCK_STATE", EntityDataSerializerOptBlockState, 15},
		{"VILLAGER_DATA", EntityDataSerializerVillagerData, 18},
		{"OPTIONAL_UNSIGNED_INT (firework)", EntityDataSerializerOptionalUnsignedInt, 19},
		{"OPTIONAL_UNSIGNED_INT (frog)", EntityDataSerializerOptionalUnsigned, 19},
		{"POSE", EntityDataSerializerPose, 20},
		{"CAT_VARIANT", EntityDataSerializerCatVariant, 21},
		{"CAT_SOUND_VARIANT", EntityDataSerializerCatSoundVariant2612, 22},
		{"WOLF_VARIANT", EntityDataSerializerWolfVariant, 25},
		{"WOLF_SOUND_VARIANT", EntityDataSerializerWolfSoundVariant2612, 26},
		{"FROG_VARIANT", EntityDataSerializerFrogVariant, 27},
		{"ZOMBIE_NAUTILUS_VARIANT", EntityDataSerializerZombieNautilusVar, 32},
		{"PAINTING_VARIANT", EntityDataSerializerPaintingVariant, 34},
		{"SNIFFER_STATE", EntityDataSerializerSnifferState, 35},
		{"ARMADILLO_STATE", EntityDataSerializerArmadilloState, 36},
		{"COPPER_GOLEM_STATE", EntityDataSerializerCopperGolemState, 37},
		{"WEATHERING_COPPER_STATE", EntityDataSerializerWeatheringCopperState, 38},
		{"HUMANOID_ARM", EntityDataSerializerHumanoidArm, 42},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Errorf("EntityDataSerializers.%s = %d, want %d (MC 26.1.2 protocol 775)", tc.name, tc.got, tc.want)
		}
	}

	// Verify exact wire bytes for swimming pose update.
	pkt := EncodePlayerSharedFlagsAndPoseDataPacket(42, EntitySharedFlagSprinting|EntitySharedFlagSwimming, PoseSwimming)
	r := protocol.NewReader(pkt)
	eid, err := r.VarInt()
	if err != nil || eid != 42 {
		t.Fatalf("eid=%d err=%v, want 42", eid, err)
	}
	idx0, _ := r.ReadByte()
	ser0, _ := r.VarInt()
	flags, _ := r.ReadByte()
	if idx0 != 0 || ser0 != 0 || flags != (EntitySharedFlagSprinting|EntitySharedFlagSwimming) {
		t.Fatalf("entry0=(idx=%d ser=%d flags=0x%02x), want (0, 0, 0x18)", idx0, ser0, flags)
	}
	idx1, _ := r.ReadByte()
	ser1, _ := r.VarInt()
	pose, _ := r.VarInt()
	term, _ := r.ReadByte()
	if idx1 != 6 || ser1 != 20 || pose != 3 || term != 0xFF {
		t.Fatalf("entry1=(idx=%d ser=%d pose=%d term=0x%02x), want (6, 20, 3, 0xFF)", idx1, ser1, pose, term)
	}
}

func TestHandlePlayerFallBlockMitigations(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "FallTester")
	cache := srv.Chunks()
	landY := world.FlatSurfaceY + 1 // player lands at float64(landY), supporting block at landY-1

	resetHealth := func() {
		sess.SetInvulnerableTicks(0)
		sess.SetSneaking(false)
		sess.ResetFallDistance()
		srv.HealPlayer(sess, 20.0)
	}

	// Helper: 13-block fall -> base raw fall damage = ceil(13 - 3) = 10.0.
	fall13 := func(bx, bz int) float32 {
		srv.SetPlayerTransform(sess, float64(bx)+0.5, float64(landY), float64(bz)+0.5, 0, 0, true)
		return srv.HandlePlayerFall(sess, float64(landY)+13.0, float64(landY), false, true)
	}

	// 1. Slime block: 0x when not sneaking, full 10.0 when sneaking.
	resetHealth()
	cache.SetBlock(20, landY-1, 20, mustHazardBlockState(t, "minecraft:slime_block", nil))
	if dmg := fall13(20, 20); dmg != 0 || sess.Health() != 20.0 {
		t.Fatalf("slime_block (standing) fall dmg = %v hp=%v, want 0 / 20.0", dmg, sess.Health())
	}
	resetHealth()
	sess.SetSneaking(true)
	if dmg := fall13(20, 20); dmg != 10.0 || sess.Health() != 10.0 {
		t.Fatalf("slime_block (sneaking) fall dmg = %v hp=%v, want 10.0 / 10.0", dmg, sess.Health())
	}

	// 2. Hay block & honey block: 0.2x (-80% -> 2.0 damage on 13-block fall).
	for i, name := range []string{"minecraft:hay_block", "minecraft:honey_block"} {
		resetHealth()
		bx := 22 + i
		cache.SetBlock(bx, landY-1, 20, mustHazardBlockState(t, name, nil))
		dmg := fall13(bx, 20)
		if math.Abs(float64(dmg-2.0)) > 1e-4 || math.Abs(float64(sess.Health()-18.0)) > 1e-4 {
			t.Fatalf("%s fall dmg = %v hp=%v, want 2.0 / 18.0", name, dmg, sess.Health())
		}
	}

	// 3. Beds (*_bed): 0.5x (-50% -> 5.0 damage on 13-block fall).
	resetHealth()
	cache.SetBlock(24, landY-1, 20, mustHazardBlockState(t, "minecraft:red_bed", nil))
	if dmg := fall13(24, 20); math.Abs(float64(dmg-5.0)) > 1e-4 || math.Abs(float64(sess.Health()-15.0)) > 1e-4 {
		t.Fatalf("red_bed fall dmg = %v hp=%v, want 5.0 / 15.0", dmg, sess.Health())
	}

	// 4. Lava: 0.5x (-50% -> 5.0 damage on 13-block fall).
	resetHealth()
	cache.SetBlock(25, landY, 20, world.StateLava)
	if dmg := fall13(25, 20); math.Abs(float64(dmg-5.0)) > 1e-4 || math.Abs(float64(sess.Health()-15.0)) > 1e-4 {
		t.Fatalf("lava fall dmg = %v hp=%v, want 5.0 / 15.0", dmg, sess.Health())
	}

	// 5. Fall-resetting blocks: 0x damage and fallDistance reset to 0.
	resetBlocks := []string{
		"minecraft:cobweb",
		"minecraft:powder_snow",
		"minecraft:vine",
		"minecraft:ladder",
		"minecraft:scaffolding",
		"minecraft:sweet_berry_bush",
		"minecraft:weeping_vines",
		"minecraft:twisting_vines",
		"minecraft:cave_vines",
	}
	for i, name := range resetBlocks {
		resetHealth()
		bx := 30 + i
		cache.SetBlock(bx, landY, 20, mustHazardBlockState(t, name, nil))
		if dmg := fall13(bx, 20); dmg != 0 || sess.Health() != 20.0 || sess.FallDistance() != 0 {
			t.Fatalf("%s fall dmg = %v hp=%v fallDist=%v, want 0 / 20.0 / 0", name, dmg, sess.Health(), sess.FallDistance())
		}
	}
}

func TestHandlePlayerInteractPacketOffHand(t *testing.T) {
	srv, sess, _ := newHazardTestServerAndPlayer(t, "OffHandUser")
	baseY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 8.5, baseY, 8.5, 0, 0, true)

	// 1. Off-hand interact with a villager while sneaking feeds bread from off-hand!
	vilID, err := srv.SpawnVillager(9.5, baseY, 8.5, VillagerProfessionFarmer, 1)
	if err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	sess.SetInventorySlot(OffHandContainerSlot, world.NewNamedItemStack("minecraft:bread", 2))
	w := protocol.NewWriter(16)
	w.VarInt(vilID)
	w.VarInt(InteractActionInteract)
	w.VarInt(HandOffHand)
	w.Bool(true) // sneaking
	if err := srv.HandlePlayerInteractPacket(sess, protocol.NewReader(w.Bytes())); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(villager off-hand): %v", err)
	}
	if rem := sess.InventorySlot(OffHandContainerSlot).Count; rem != 1 {
		t.Fatalf("off-hand bread count after feeding villager = %d, want 1", rem)
	}

	// 2. Off-hand InteractAt with a boat mounts the player (not silently dropped).
	boatID, _ := srv.SpawnVehicle(world.DimensionOverworld, "minecraft:oak_boat", 8.5, baseY, 9.5, 0)
	if boatID <= 0 {
		t.Fatal("failed to spawn oak_boat")
	}
	wBoat := protocol.NewWriter(24)
	wBoat.VarInt(boatID)
	wBoat.VarInt(InteractActionInteractAt)
	wBoat.Float32(0)
	wBoat.Float32(0.5)
	wBoat.Float32(0)
	wBoat.VarInt(HandOffHand)
	wBoat.Bool(false)
	if err := srv.HandlePlayerInteractPacket(sess, protocol.NewReader(wBoat.Bytes())); err != nil {
		t.Fatalf("HandlePlayerInteractPacket(boat off-hand InteractAt): %v", err)
	}
	if mounted := srv.PlayerMountedVehicle(sess); mounted != boatID {
		t.Fatalf("PlayerMountedVehicle after off-hand InteractAt = %d, want %d", mounted, boatID)
	}
}
