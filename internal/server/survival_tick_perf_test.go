package server

import (
	"fmt"
	"testing"

	"regionio/internal/world"
)

func newSurvivalPerfServer(tb testing.TB) (*Server, *world.Cache) {
	tb.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cache := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, cache)
	if err != nil {
		tb.Fatalf("NewWithCache: %v", err)
	}
	tb.Cleanup(func() {
		srv.Close()
	})
	return srv, srv.DimensionChunks(world.DimensionOverworld)
}

func registerSurvivalPerfPlayers(tb testing.TB, srv *Server, count int, gameMode uint8) []*PlayerSession {
	tb.Helper()
	players := make([]*PlayerSession, 0, count)
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("SurvPerf%d", i)
		sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
			return nil
		})
		if err != nil {
			tb.Fatalf("RegisterPlayer(%s): %v", name, err)
		}
		_ = srv.SetPlayerGameMode(sess, gameMode)
		srv.SetPlayerTransform(sess, float64(8+(i%4)*4)+0.5, 5.0, float64(8+(i/4)*4)+0.5, 0, 0, true)
		players = append(players, sess)
	}
	return players
}

func BenchmarkTickAllPlayersHungerIdle(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, _ := newSurvivalPerfServer(b)
			registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickAllPlayersHunger()
			}
		})
	}
}

func BenchmarkTickAllPlayersHungerActive(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, _ := newSurvivalPerfServer(b)
			players := registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			for i, p := range players {
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectSpeed, 1000000, 1))
				if i%2 == 0 {
					srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectRegeneration, 1000000, 0))
					srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHunger, 1000000, 0))
				}
				p.mu.Lock()
				p.health = 16.0
				p.foodLevel = 20
				p.foodSaturation = 5.0
				p.mu.Unlock()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if i%10 == 0 {
					for _, p := range players {
						p.mu.Lock()
						if p.health >= 19.5 {
							p.health = 16.0
						}
						p.foodLevel = 20
						p.foodSaturation = 5.0
						p.mu.Unlock()
					}
				}
				srv.TickAllPlayersHunger()
			}
		})
	}
}

func BenchmarkTickAllPlayersBlockBreakingIdle(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, _ := newSurvivalPerfServer(b)
			registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickAllPlayersBlockBreaking()
			}
		})
	}
}

func BenchmarkTickAllPlayersBlockBreakingActive(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, cache := newSurvivalPerfServer(b)
			players := registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			obsidian, ok := world.DefaultBlockStateID("minecraft:obsidian")
			if !ok {
				b.Fatalf("missing minecraft:obsidian state")
			}
			pickaxe := world.NewNamedItemStack("minecraft:diamond_pickaxe", 1)
			for i, p := range players {
				bx := 8 + (i%4)*4 + 1
				by := 5
				bz := 8 + (i/4)*4
				cache.SetBlock(bx, by, bz, obsidian)
				p.SetSelectedSlot(0)
				p.SetInventorySlot(world.HotbarContainerOffset, pickaxe)
				SetSlotItemMeta(p, world.HotbarContainerOffset, ItemMeta{
					Enchantments: map[string]int{"minecraft:efficiency": 2},
				})
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHaste, 1000000, 0))
				srv.HandlePlayerBlockBreakAction(p, bx, by, bz, PlayerActionStartDestroyBlock, 1)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.TickAllPlayersBlockBreaking()
			}
		})
	}
}

func BenchmarkPlayerBlockDestroyProgressPerTick(b *testing.B) {
	srv, _ := newSurvivalPerfServer(b)
	players := registerSurvivalPerfPlayers(b, srv, 1, GameModeSurvival)
	p := players[0]
	stone, ok := world.DefaultBlockStateID("minecraft:stone")
	if !ok {
		b.Fatalf("missing minecraft:stone state")
	}
	p.SetSelectedSlot(0)
	p.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_pickaxe", 1))
	SetSlotItemMeta(p, world.HotbarContainerOffset, ItemMeta{
		Enchantments: map[string]int{"minecraft:efficiency": 5},
	})
	srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHaste, 1000000, 1))
	b.ReportAllocs()
	b.ResetTimer()
	var sink float64
	for i := 0; i < b.N; i++ {
		sink += srv.PlayerBlockDestroyProgressPerTick(p, stone)
	}
	if sink == -1 {
		b.Fatal(sink)
	}
}

func BenchmarkTickPlayerEffectsActive(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, _ := newSurvivalPerfServer(b)
			players := registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			for _, p := range players {
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectSpeed, 1000000, 1))
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHaste, 1000000, 0))
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectResistance, 1000000, 0))
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectNightVision, 1000000, 0))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, p := range players {
					srv.TickPlayerEffects(p)
				}
			}
		})
	}
}

func BenchmarkTickAllEntityEffects(b *testing.B) {
	b.Run("Idle", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickAllEntityEffects()
		}
	})
	b.Run("64", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		for i := 0; i < 64; i++ {
			id, err := srv.SpawnMobInDimension(world.DimensionOverworld, float64(i%8)*2, 5.0, float64(i/8)*2, "minecraft:zombie")
			if err != nil {
				b.Fatalf("SpawnMob: %v", err)
			}
			srv.ApplyEntityEffectScaled(id, NewStatusEffectInstance(EffectSpeed, 1000000, 0), 1.0)
			srv.ApplyEntityEffectScaled(id, NewStatusEffectInstance(EffectResistance, 1000000, 0), 1.0)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickAllEntityEffects()
		}
	})
}

func BenchmarkTryPickupItems(b *testing.B) {
	b.Run("Idle/16", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		players := registerSurvivalPerfPlayers(b, srv, 16, GameModeSurvival)
		// Spawn 100 item entities nearby (with PickupDelay > 0 or outside pickup radius) to simulate busy chunks.
		stack := world.NewNamedItemStack("minecraft:cobblestone", 1)
		for i := 0; i < 100; i++ {
			id, _ := srv.SpawnItemEntityInDimension(world.DimensionOverworld, float64(i%10)*2+0.5, 5.0, float64(i/10)*2+0.5, stack)
			srv.Entities().Update(id, func(e *world.Entity) {
				e.PickupDelay = 40
			})
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, p := range players {
				srv.TryPickupItems(p)
			}
		}
	})

	b.Run("Empty/16", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		players := registerSurvivalPerfPlayers(b, srv, 16, GameModeSurvival)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, p := range players {
				srv.TryPickupItems(p)
			}
		}
	})
}

func BenchmarkStepPlayerFluidAndBubbleColumn(b *testing.B) {
	for _, count := range []int{16} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			srv, _ := newSurvivalPerfServer(b)
			players := registerSurvivalPerfPlayers(b, srv, count, GameModeSurvival)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, p := range players {
					srv.StepPlayerFluidAndBubbleColumn(p)
				}
			}
		})
	}
}

func BenchmarkTickItemCooldowns(b *testing.B) {
	b.Run("Idle/16", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		players := registerSurvivalPerfPlayers(b, srv, 16, GameModeSurvival)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, p := range players {
				p.TickItemCooldowns()
			}
		}
	})
	b.Run("Active/16", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		players := registerSurvivalPerfPlayers(b, srv, 16, GameModeSurvival)
		for _, p := range players {
			p.SetItemCooldown("minecraft:ender_pearl", 1000000)
			p.SetItemCooldown("minecraft:chorus_fruit", 1000000)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, p := range players {
				p.TickItemCooldowns()
			}
		}
	})
}

func BenchmarkTickDispenserProjectiles(b *testing.B) {
	b.Run("Idle", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickDispenserProjectiles()
		}
	})
	b.Run("32", func(b *testing.B) {
		srv, _ := newSurvivalPerfServer(b)
		ds := srv.dispenserState()
		ds.mu.Lock()
		for i := 0; i < 32; i++ {
			id := srv.Entities().Add(&world.Entity{
				TypeName:  "minecraft:arrow",
				Dimension: world.DimensionOverworld,
				X:         float64(i * 2),
				Y:         60.0,
				Z:         0,
			})
			ds.projectiles[id] = &DispenserProjectile{
				EntityID:  id,
				TypeName:  "minecraft:arrow",
				Dimension: world.DimensionOverworld,
				X:         float64(i * 2),
				Y:         60.0,
				Z:         0,
				VX:        0.01,
				VY:        0.0,
				VZ:        0.0,
				MaxTicks:  10000000,
			}
		}
		ds.mu.Unlock()
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			srv.TickDispenserProjectiles()
		}
	})
}

func TestSurvivalTickParityHungerEffectsAndEating(t *testing.T) {
	srv, _ := newSurvivalPerfServer(t)
	players := registerSurvivalPerfPlayers(t, srv, 2, GameModeSurvival)
	p := players[0]

	// 1. Canonical effect ID fast-path equivalence against fallback normalization.
	cases := []struct {
		in   string
		want string
	}{
		{"minecraft:speed", "minecraft:speed"},
		{"speed", "minecraft:speed"},
		{"  MINECRAFT:REGENERATION  ", "minecraft:regeneration"},
		{"minecraft:Night_Vision", "minecraft:night_vision"},
		{"minecraft:haste ", "minecraft:haste"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := canonicalEffectID(tc.in); got != tc.want {
			t.Fatalf("canonicalEffectID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// 2. Sorted player effects tracker: add out-of-order, verify alphabetical order,
	// periodic ticks, absorption cleanup, and exact expiration.
	srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectSpeed, 5, 1))
	srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectAbsorption, 3, 0))
	srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHunger, 4, 1))
	if !HasActiveHungerOrHealthEffects(p) {
		t.Fatalf("expected HasActiveHungerOrHealthEffects=true with EffectHunger")
	}
	if p.AbsorptionHealth() != 4.0 {
		t.Fatalf("AbsorptionHealth = %v, want 4.0", p.AbsorptionHealth())
	}
	effs := p.PlayerEffects()
	if len(effs) != 3 || effs[0].ID != EffectAbsorption || effs[1].ID != EffectHunger || effs[2].ID != EffectSpeed {
		t.Fatalf("unexpected sorted PlayerEffects order: %+v", effs)
	}

	for tick := 0; tick < 3; tick++ {
		srv.TickAllPlayersHunger()
	}
	if p.HasPlayerEffect(EffectAbsorption) {
		t.Fatalf("expected EffectAbsorption to expire after 3 ticks")
	}
	if p.AbsorptionHealth() != 0 {
		t.Fatalf("expected AbsorptionHealth to clear to 0 on expiry, got %v", p.AbsorptionHealth())
	}
	if !p.HasPlayerEffect(EffectHunger) || !p.HasPlayerEffect(EffectSpeed) {
		t.Fatalf("expected hunger and speed to remain after 3 ticks")
	}
	// Tick 2 more times so both hunger (4t) and speed (5t) expire.
	srv.TickAllPlayersHunger()
	srv.TickAllPlayersHunger()
	if len(p.PlayerEffects()) != 0 {
		t.Fatalf("expected all effects expired after 5 ticks, got %+v", p.PlayerEffects())
	}
	if HasActiveHungerOrHealthEffects(p) {
		t.Fatalf("expected HasActiveHungerOrHealthEffects=false after expiry")
	}
	// Hunger II adds 0.005 * 2 = 0.01 per tick over 4 ticks = 0.04 exhaustion.
	if ex := p.FoodExhaustion(); ex < 0.039 || ex > 0.041 {
		t.Fatalf("FoodExhaustion after 4 ticks of Hunger II = %v, want ~0.04", ex)
	}

	// 3. Eating completion via TickAllPlayersHunger.
	p.mu.Lock()
	p.foodLevel = 10
	p.foodSaturation = 0
	p.mu.Unlock()
	p.SetSelectedSlot(0)
	p.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:dried_kelp", 2))
	if !srv.StartEating(p, HandMain) {
		t.Fatalf("StartEating(dried_kelp) returned false")
	}
	for tick := 0; tick < DriedKelpConsumeTicks; tick++ {
		srv.TickAllPlayersHunger()
	}
	if p.IsEating() {
		t.Fatalf("expected eating to finish after %d ticks", DriedKelpConsumeTicks)
	}
	if p.FoodLevel() != 11 {
		t.Fatalf("FoodLevel after eating dried_kelp = %d, want 11", p.FoodLevel())
	}
	if rem := p.InventorySlot(world.HotbarContainerOffset).Count; rem != 1 {
		t.Fatalf("remaining dried_kelp count = %d, want 1", rem)
	}
}

func TestSurvivalTickParityBlockDiggingProgressCacheInvalidation(t *testing.T) {
	srv, cache := newSurvivalPerfServer(t)
	players := registerSurvivalPerfPlayers(t, srv, 2, GameModeSurvival)
	digger, observer := players[0], players[1]

	var sentStages []int
	observer.send = func(id int32, body []byte) error {
		return nil
	}
	_ = sentStages

	stone, ok := world.DefaultBlockStateID("minecraft:stone")
	if !ok {
		t.Fatalf("missing minecraft:stone")
	}
	obsidian, ok := world.DefaultBlockStateID("minecraft:obsidian")
	if !ok {
		t.Fatalf("missing minecraft:obsidian")
	}
	bx, by, bz := 9, 5, 8
	cache.SetBlock(bx, by, bz, obsidian)

	// Idle server must have activeDiggers == 0.
	if rules := srv.peekHungerRules(); rules != nil && rules.activeDiggers.Load() != 0 {
		t.Fatalf("initial activeDiggers = %d, want 0", rules.activeDiggers.Load())
	}

	// Start digging obsidian bare-handed.
	digger.SetSelectedSlot(0)
	srv.HandlePlayerBlockBreakAction(digger, bx, by, bz, PlayerActionStartDestroyBlock, 1)
	if rules := srv.peekHungerRules(); rules == nil || rules.activeDiggers.Load() != 1 {
		t.Fatalf("activeDiggers after START = %v, want 1", rules)
	}

	srv.TickAllPlayersBlockBreaking()
	st := srv.peekPlayerDiggingState(digger)
	if st == nil || !st.cachedProgValid {
		t.Fatalf("expected mining progress cache to populate on first tick")
	}
	bareProg := st.cachedProgPerTick

	// Swap to Efficiency V diamond pickaxe mid-dig: cache must invalidate and speed up!
	digger.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_pickaxe", 1))
	SetSlotItemMeta(digger, world.HotbarContainerOffset, ItemMeta{
		Enchantments: map[string]int{"minecraft:efficiency": 5},
	})
	srv.TickAllPlayersBlockBreaking()
	effProg := st.cachedProgPerTick
	if effProg <= bareProg*10 {
		t.Fatalf("expected diamond pickaxe Eff V prog (%v) >> bare prog (%v)", effProg, bareProg)
	}
	wantEff := float32(srv.PlayerBlockDestroyProgressPerTick(digger, obsidian))
	if effProg != wantEff {
		t.Fatalf("cached effProg = %v, want exact %v", effProg, wantEff)
	}

	// Apply Haste II mid-dig: cache must invalidate and match direct computation.
	srv.ApplyPlayerEffect(digger, NewStatusEffectInstance(EffectHaste, 200, 1))
	srv.TickAllPlayersBlockBreaking()
	hasteProg := st.cachedProgPerTick
	wantHaste := float32(srv.PlayerBlockDestroyProgressPerTick(digger, obsidian))
	if hasteProg != wantHaste || hasteProg <= effProg {
		t.Fatalf("hasteProg = %v, want exact %v (> %v)", hasteProg, wantHaste, effProg)
	}

	// Jump off ground mid-dig: cache must invalidate (5x slower in air).
	srv.SetPlayerTransform(digger, 8.5, 5.5, 8.5, 0, 0, false)
	srv.TickAllPlayersBlockBreaking()
	airProg := st.cachedProgPerTick
	wantAir := float32(srv.PlayerBlockDestroyProgressPerTick(digger, obsidian))
	if airProg != wantAir || airProg >= hasteProg {
		t.Fatalf("airProg = %v, want exact %v (< %v)", airProg, wantAir, hasteProg)
	}

	// Submerge eye in water without Aqua Affinity: must invalidate and slow down further.
	cache.SetBlock(8, 7, 8, world.StateWater)
	srv.TickAllPlayersBlockBreaking()
	waterProg := st.cachedProgPerTick
	wantWater := float32(srv.PlayerBlockDestroyProgressPerTick(digger, obsidian))
	if waterProg != wantWater || waterProg >= airProg {
		t.Fatalf("waterProg = %v, want exact %v (< %v)", waterProg, wantWater, airProg)
	}

	// Equip Aqua Affinity helmet: must invalidate and match air speed.
	digger.SetInventorySlot(ArmorSlotHead, world.NewNamedItemStack("minecraft:diamond_helmet", 1))
	SetSlotItemMeta(digger, ArmorSlotHead, ItemMeta{
		Enchantments: map[string]int{"minecraft:aqua_affinity": 1},
	})
	srv.TickAllPlayersBlockBreaking()
	aquaProg := st.cachedProgPerTick
	wantAqua := float32(srv.PlayerBlockDestroyProgressPerTick(digger, obsidian))
	if aquaProg != wantAqua || aquaProg <= waterProg {
		t.Fatalf("aquaProg = %v, want exact %v (> %v)", aquaProg, wantAqua, waterProg)
	}

	// Replace target block with stone mid-dig: cache must invalidate for new block state.
	cache.SetBlock(bx, by, bz, stone)
	srv.TickAllPlayersBlockBreaking()
	stoneProg := st.cachedProgPerTick
	wantStone := float32(srv.PlayerBlockDestroyProgressPerTick(digger, stone))
	if stoneProg != wantStone {
		t.Fatalf("stoneProg = %v, want exact %v", stoneProg, wantStone)
	}

	// Abort digging -> activeDiggers must return to 0.
	srv.HandlePlayerBlockBreakAction(digger, bx, by, bz, PlayerActionAbortDestroyBlock, 1)
	if got := srv.peekHungerRules().activeDiggers.Load(); got != 0 {
		t.Fatalf("activeDiggers after ABORT = %d, want 0", got)
	}

	// Disconnecting while actively digging must also decrement activeDiggers back to 0.
	srv.HandlePlayerBlockBreakAction(digger, bx, by, bz, PlayerActionStartDestroyBlock, 1)
	if got := srv.peekHungerRules().activeDiggers.Load(); got != 1 {
		t.Fatalf("activeDiggers after second START = %d, want 1", got)
	}
	srv.UnregisterPlayer(digger)
	if got := srv.peekHungerRules().activeDiggers.Load(); got != 0 {
		t.Fatalf("activeDiggers after UnregisterPlayer = %d, want 0", got)
	}
}

func TestSurvivalTickParityItemPickupFluidCooldownsAndEntityEffects(t *testing.T) {
	srv, cache := newSurvivalPerfServer(t)
	players := registerSurvivalPerfPlayers(t, srv, 1, GameModeSurvival)
	p := players[0]

	// 1. Item pickup: ignores delay>0 and far items, picks up ready nearby items.
	readyID, _ := srv.SpawnItemEntityInDimension(world.DimensionOverworld, 8.5, 5.0, 8.5, world.NewNamedItemStack("minecraft:diamond", 3))
	delayedID, _ := srv.SpawnItemEntityInDimension(world.DimensionOverworld, 8.5, 5.0, 8.5, world.NewNamedItemStack("minecraft:emerald", 2))
	farID, _ := srv.SpawnItemEntityInDimension(world.DimensionOverworld, 14.0, 5.0, 14.0, world.NewNamedItemStack("minecraft:gold_ingot", 4))
	srv.Entities().Update(readyID, func(e *world.Entity) { e.PickupDelay = 0 })
	srv.Entities().Update(delayedID, func(e *world.Entity) { e.PickupDelay = 10 })
	srv.Entities().Update(farID, func(e *world.Entity) { e.PickupDelay = 0 })

	if got := srv.TryPickupItems(p); got != 3 {
		t.Fatalf("TryPickupItems = %d, want 3", got)
	}
	if srv.Entities().Get(readyID) != nil {
		t.Fatalf("expected picked up diamond entity to be removed")
	}
	if srv.Entities().Get(delayedID) == nil || srv.Entities().Get(farID) == nil {
		t.Fatalf("expected delayed and far items to remain in world")
	}

	// 2. Cooldowns fast path: idle -> active -> expired -> idle.
	if p.IsItemOnCooldown("minecraft:ender_pearl") {
		t.Fatalf("unexpected cooldown before SetItemCooldown")
	}
	p.SetItemCooldown("minecraft:ender_pearl", 2)
	if !p.IsItemOnCooldown("minecraft:ender_pearl") {
		t.Fatalf("expected cooldown active after SetItemCooldown")
	}
	p.TickItemCooldowns()
	if !p.IsItemOnCooldown("minecraft:ender_pearl") {
		t.Fatalf("expected cooldown active after 1 tick")
	}
	p.TickItemCooldowns()
	if p.IsItemOnCooldown("minecraft:ender_pearl") {
		t.Fatalf("expected cooldown expired after 2 ticks")
	}

	// 3. Fluid & bubble column transitions (enter bubble column -> exit to air).
	bcState, ok := world.BlockStateByName("minecraft:bubble_column", map[string]string{"drag": "false"})
	if !ok {
		t.Fatalf("missing bubble_column state")
	}
	cache.SetBlock(8, 5, 8, bcState)
	_, vy, _, inBC, inWater := srv.StepPlayerFluidAndBubbleColumn(p)
	if !inBC || !inWater || vy <= 0 {
		t.Fatalf("bubble column step = (vy=%v, inBC=%v, inWater=%v), want upward bubble velocity", vy, inBC, inWater)
	}
	cache.SetBlock(8, 5, 8, world.StateAir)
	_, vy2, _, inBC2, inWater2 := srv.StepPlayerFluidAndBubbleColumn(p)
	if inBC2 || inWater2 || vy2 != 0 {
		t.Fatalf("air step after bubble column = (vy=%v, inBC=%v, inWater=%v), want all false/0", vy2, inBC2, inWater2)
	}
	st := peekSurvivalState(p)
	if st == nil || st.inBubble.Load() {
		t.Fatalf("expected inBubble flag to reset to false after leaving bubble column")
	}

	// 4. Entity effects liveSet path (>= 8 entities): tick, expire, and prune removed entity.
	mobIDs := make([]int32, 0, 10)
	for i := 0; i < 10; i++ {
		id, err := srv.SpawnMobInDimension(world.DimensionOverworld, float64(i)*2, 5.0, 20.0, "minecraft:zombie")
		if err != nil {
			t.Fatalf("SpawnMob: %v", err)
		}
		srv.ApplyEntityEffectScaled(id, NewStatusEffectInstance(EffectSpeed, 2, 0), 1.0)
		mobIDs = append(mobIDs, id)
	}
	srv.Entities().Remove(mobIDs[0])
	srv.TickAllEntityEffects()
	if srv.HasEntityEffect(mobIDs[0], EffectSpeed) {
		t.Fatalf("expected removed entity's effects to be pruned")
	}
	if !srv.HasEntityEffect(mobIDs[1], EffectSpeed) {
		t.Fatalf("expected live entity to still have speed after 1 tick")
	}
	srv.TickAllEntityEffects()
	if srv.HasEntityEffect(mobIDs[1], EffectSpeed) {
		t.Fatalf("expected speed to expire after 2 ticks")
	}
	if es := srv.peekEntityEffectState(); es != nil && es.activeCount.Load() != 0 {
		t.Fatalf("expected entityEffectTracker activeCount == 0 after all expired, got %d", es.activeCount.Load())
	}
}

func TestSurvivalTickConcurrentRace(t *testing.T) {
	srv, cache := newSurvivalPerfServer(t)
	players := registerSurvivalPerfPlayers(t, srv, 8, GameModeSurvival)
	obsidian, ok := world.DefaultBlockStateID("minecraft:obsidian")
	if !ok {
		t.Fatalf("missing minecraft:obsidian")
	}
	for i, p := range players {
		bx := 8 + (i%4)*4 + 1
		by := 5
		bz := 8 + (i/4)*4
		cache.SetBlock(bx, by, bz, obsidian)
		p.SetSelectedSlot(0)
		p.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_pickaxe", 1))
	}
	mobIDs := make([]int32, 0, 8)
	for i := 0; i < 8; i++ {
		id, err := srv.SpawnMobInDimension(world.DimensionOverworld, float64(i)*2, 5.0, 24.0, "minecraft:zombie")
		if err != nil {
			t.Fatalf("SpawnMob: %v", err)
		}
		mobIDs = append(mobIDs, id)
	}

	stop := make(chan struct{})
	done := make(chan struct{}, 6)

	// 1. 20-TPS tick loop goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 60; i++ {
			srv.TickAllPlayersHunger()
			srv.TickAllPlayersBlockBreaking()
			srv.TickAllEntityEffects()
			srv.TickDispenserProjectiles()
		}
	}()

	// 2. Concurrent hunger/eating/effects mutator goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 60; i++ {
			p := players[i%len(players)]
			srv.AddExhaustion(p, 0.25)
			if i%3 == 0 {
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectSpeed, 10, 0))
				srv.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectHaste, 10, 0))
			} else if i%5 == 0 {
				srv.RemovePlayerEffect(p, EffectHaste)
			}
			_ = HasActiveHungerOrHealthEffects(p)
			p.SetItemCooldown("minecraft:ender_pearl", 5)
			p.TickItemCooldowns()
		}
	}()

	// 3. Concurrent block digging & enchantment metadata mutator goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 60; i++ {
			idx := i % len(players)
			p := players[idx]
			bx := 8 + (idx%4)*4 + 1
			by := 5
			bz := 8 + (idx/4)*4
			if i%2 == 0 {
				SetSlotItemMeta(p, world.HotbarContainerOffset, ItemMeta{
					Enchantments: map[string]int{"minecraft:efficiency": (i % 5) + 1},
				})
				srv.HandlePlayerBlockBreakAction(p, bx, by, bz, PlayerActionStartDestroyBlock, 1)
			} else {
				srv.HandlePlayerBlockBreakAction(p, bx, by, bz, PlayerActionAbortDestroyBlock, 1)
			}
		}
	}()

	// 4. Concurrent item spawn & pickup + fluid step goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 60; i++ {
			p := players[i%len(players)]
			if i%4 == 0 {
				id, _ := srv.SpawnItemEntityInDimension(world.DimensionOverworld, 8.5, 5.0, 8.5, world.NewNamedItemStack("minecraft:cobblestone", 1))
				srv.Entities().Update(id, func(e *world.Entity) { e.PickupDelay = 0 })
			}
			srv.TryPickupItems(p)
			srv.StepPlayerFluidAndBubbleColumn(p)
		}
	}()

	// 5. Concurrent entity effects mutator goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 60; i++ {
			id := mobIDs[i%len(mobIDs)]
			srv.ApplyEntityEffectScaled(id, NewStatusEffectInstance(EffectRegeneration, 10, 0), 1.0)
			_ = srv.HasEntityEffect(id, EffectRegeneration)
		}
	}()

	// 6. Concurrent join/leave churn goroutine.
	go func() {
		defer func() { done <- struct{}{} }()
		for i := 0; i < 20; i++ {
			name := fmt.Sprintf("ChurnPlayer%d", i)
			sess, err := srv.RegisterPlayer(Profile{Name: name, UUID: OfflineUUID(name)}, func(int32, []byte) error {
				return nil
			})
			if err != nil {
				continue
			}
			_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
			srv.SetPlayerTransform(sess, 8.5, 5.0, 8.5, 0, 0, true)
			srv.HandlePlayerBlockBreakAction(sess, 9, 5, 8, PlayerActionStartDestroyBlock, 1)
			srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectSpeed, 20, 0))
			srv.UnregisterPlayer(sess)
		}
	}()

	for i := 0; i < 6; i++ {
		<-done
	}
	close(stop)
}
