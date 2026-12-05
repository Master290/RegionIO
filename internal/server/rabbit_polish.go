package server

import (
	"errors"
	"math"
	"math/rand"
	"strconv"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 2. RABBIT (minecraft:rabbit) — Variants, Toast, Killer Bunny, Panic, Crops
// ============================================================================

// EncodeRabbitEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `AgeableMob.DATA_BABY_ID` (16, BOOLEAN) and `Rabbit.DATA_TYPE_ID`
// (17, INT) for protocol 775.
func EncodeRabbitEntityDataPacket(entityID int32, isBaby bool, variant int32) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)

	w.Byte(EntityDataAgeableBabyID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(isBaby)

	w.Byte(EntityDataRabbitVariantID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(variant)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeRabbitEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeRabbitEntityDataPacket.
func DecodeRabbitEntityDataPacket(data []byte) (entityID int32, isBaby bool, variant int32, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, 0, err
		}
		if idx == 0xFF {
			return entityID, isBaby, variant, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, 0, err
		}
		switch idx {
		case EntityDataAgeableBabyID:
			if ser != EntityDataSerializerBool {
				return 0, false, 0, errors.New("rabbit: unexpected baby serializer")
			}
			isBaby, err = r.Bool()
			if err != nil {
				return 0, false, 0, err
			}
		case EntityDataRabbitVariantID:
			if ser != EntityDataSerializerInt {
				return 0, false, 0, errors.New("rabbit: unexpected variant serializer")
			}
			variant, err = r.VarInt()
			if err != nil {
				return 0, false, 0, err
			}
		default:
			return 0, false, 0, errors.New("rabbit: unexpected entity data index")
		}
	}
}

// ResolveRabbitVariantForBiome resolves the vanilla 26.1.2 `Rabbit.Variant`
// (`0..5`) for `biomeName`:
//   - Snowy / frozen biomes: `80%` `RabbitVariantWhite` (`1`), `20%` `RabbitVariantWhiteSplotched` (`3`)
//   - Desert / badlands biomes: `100%` `RabbitVariantGold` (`4`)
//   - Other biomes: `50%` `RabbitVariantBrown` (`0`), `40%` `RabbitVariantSalt` (`5`), `10%` `RabbitVariantBlack` (`2`).
func ResolveRabbitVariantForBiome(biomeName string, rng *rand.Rand) int32 {
	switch canonicalResourceName(biomeName) {
	case "minecraft:snowy_plains", "minecraft:ice_spikes", "minecraft:snowy_taiga",
		"minecraft:snowy_beach", "minecraft:snowy_slopes", "minecraft:grove",
		"minecraft:frozen_peaks", "minecraft:jagged_peaks", "minecraft:frozen_river",
		"minecraft:frozen_ocean", "minecraft:deep_frozen_ocean":
		if rng != nil && rng.Intn(100) >= 80 {
			return RabbitVariantWhiteSplotched
		}
		return RabbitVariantWhite
	case "minecraft:desert", "minecraft:badlands", "minecraft:eroded_badlands", "minecraft:wooded_badlands":
		return RabbitVariantGold
	default:
		if rng == nil {
			return RabbitVariantBrown
		}
		r := rng.Intn(100)
		switch {
		case r < 50:
			return RabbitVariantBrown
		case r < 90:
			return RabbitVariantSalt
		default:
			return RabbitVariantBlack
		}
	}
}

// InheritRabbitVariant computes a bred baby rabbit's variant from its two parents
// (`47.5%` parent A, `47.5%` parent B, `5%` biome-based variant).
func InheritRabbitVariant(parentAVariant, parentBVariant int32, biomeName string, rng *rand.Rand) int32 {
	if rng == nil {
		return parentAVariant
	}
	r := rng.Float64()
	if r < 0.475 {
		return parentAVariant
	}
	if r < 0.95 {
		return parentBVariant
	}
	return ResolveRabbitVariantForBiome(biomeName, rng)
}

// IsRabbitFoodItem reports whether itemName is a valid rabbit temptation and
// breeding food (`minecraft:carrot`, `minecraft:golden_carrot`, `minecraft:dandelion`).
func IsRabbitFoodItem(itemName string) bool {
	switch canonicalResourceName(itemName) {
	case "minecraft:carrot", "minecraft:golden_carrot", "minecraft:dandelion":
		return true
	default:
		return false
	}
}

// SpawnRabbit spawns a `minecraft:rabbit` (`3.0 HP`) at `(x, y, z)` in `dimension`.
// Passing `variant < 0` automatically selects a biome-appropriate variant.
func (s *Server) SpawnRabbit(dimension string, x, y, z float64, baby bool, variant int32, rng *rand.Rand) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	if variant < 0 {
		biome := "minecraft:plains"
		if cache := s.DimensionChunks(normDim); cache != nil {
			biome = inferBiomeAtPosition(cache, int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z)))
		}
		variant = ResolveRabbitVariantForBiome(biome, rng)
	}

	typeID := ResolveEntityTypeID(MobTypeRabbit)
	if typeID < 0 {
		typeID = EntityTypeRabbitID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeRabbit,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultRabbitMaxHealth
	mem.lastHealth = DefaultRabbitMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	cm.rabbits[id] = &RabbitState{
		EntityID:  id,
		Dimension: normDim,
		Variant:   variant,
	}
	cm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeRabbitEntityDataPacket(id, baby, variant))
	}
	return id, nil
}

func (s *Server) ensureRabbitState(entityID int32) *RabbitState {
	if s == nil || entityID <= 0 {
		return nil
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	defer cm.mu.Unlock()
	rs, ok := cm.rabbits[entityID]
	if !ok || rs == nil {
		dim := world.DimensionOverworld
		if s.entities != nil {
			if ent := s.entities.Get(entityID); ent != nil {
				dim = ent.EffectiveDimension()
			}
		}
		rs = &RabbitState{
			EntityID:  entityID,
			Dimension: dim,
			Variant:   RabbitVariantBrown,
		}
		cm.rabbits[entityID] = rs
	}
	return rs
}

// GetRabbitState returns a snapshot of the RabbitState for entityID.
func (s *Server) GetRabbitState(entityID int32) (RabbitState, bool) {
	if s == nil || entityID <= 0 {
		return RabbitState{}, false
	}
	cm := s.creakingRabbitMgr()
	cm.mu.RLock()
	rs, ok := cm.rabbits[entityID]
	var out RabbitState
	if ok && rs != nil {
		out = *rs
	}
	cm.mu.RUnlock()
	return out, ok && rs != nil
}

// SetRabbitVariant updates a rabbit's variant (`0..5` or `99` for The Killer Bunny)
// and broadcasts `EncodeRabbitEntityDataPacket`.
func (s *Server) SetRabbitVariant(entityID int32, variant int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRabbit {
		return false
	}
	rs := s.ensureRabbitState(entityID)
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	rs.Variant = variant
	cm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeRabbitEntityDataPacket(entityID, s.IsMobBaby(entityID), variant))
	return true
}

// ApplyRabbitCustomName applies a custom Name Tag to a `minecraft:rabbit`:
//   - Naming a rabbit `"Toast"` activates the special Toast memorial skin (`IsToast = true`).
//   - Naming a rabbit `"The Killer Bunny"` sets its variant to `RabbitVariantEvil` (`99`).
func (s *Server) ApplyRabbitCustomName(entityID int32, customName string) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRabbit {
		return false
	}
	trimmed := strings.TrimSpace(customName)
	rs := s.ensureRabbitState(entityID)
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	rs.CustomName = trimmed
	if trimmed == "Toast" {
		rs.IsToast = true
	}
	if trimmed == "The Killer Bunny" {
		rs.Variant = RabbitVariantEvil
	}
	variant := rs.Variant
	cm.mu.Unlock()

	if trimmed == "The Killer Bunny" {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeRabbitEntityDataPacket(entityID, s.IsMobBaby(entityID), variant))
	}
	return true
}

// InteractWithRabbit handles right-clicking a `minecraft:rabbit` with a Name Tag
// (`"Toast"` / `"The Killer Bunny"`) or rabbit food (`carrot`, `golden_carrot`, `dandelion`).
func (s *Server) InteractWithRabbit(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRabbit {
		return false, 0
	}
	held := session.HeldItem()
	if held.IsEmpty() {
		return false, 0
	}
	heldID := canonicalResourceName(held.ResolvedID())

	// 1. Check Name Tag ("Toast" or "The Killer Bunny").
	if heldID == "minecraft:name_tag" {
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		meta := GetSlotItemMeta(session, slotIdx)
		if meta.CustomName != "" {
			s.ApplyRabbitCustomName(entityID, meta.CustomName)
			consumeOneHeldItemInSurvival(session)
			return true, 0
		}
	}

	// 2. Check rabbit breeding / growth food (`carrot`, `golden_carrot`, `dandelion`).
	if !IsRabbitFoodItem(heldID) {
		return false, 0
	}
	if s.IsMobBaby(entityID) {
		fed, _ := s.FeedBabyMob(session, entityID, heldID)
		return fed, 0
	}
	if s.MobBreedCooldown(entityID) <= 0 && s.MobInLoveTicks(entityID) <= 0 {
		consumeOneHeldItemInSurvival(session)
		s.SetMobInLove(entityID, AnimalLoveDurationTicks, session)
		offspringID, _ = s.TryBreedMobWithNearbyMate(entityID, AnimalBreedRange, rng)
		return true, offspringID
	}
	return false, 0
}

// TryRabbitRaidCarrotsAt checks for a `minecraft:carrots` crop block at or
// adjacent to the rabbit with `entityID`; if found with `age > 0`, decrements
// `age` by 1 (or turns `age == 0` into `minecraft:air`) and sets `MoreCarrotTicks = 40`.
func (s *Server) TryRabbitRaidCarrotsAt(entityID int32) (raided bool, newAge int) {
	if s == nil || s.entities == nil || !s.MobGriefing() || entityID <= 0 {
		return false, -1
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRabbit {
		return false, -1
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false, -1
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))

	for dy := 0; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			for dz := -1; dz <= 1; dz++ {
				cx, cy, cz := bx+dx, by+dy, bz+dz
				if cy < world.MinY || cy >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(cx, cy, cz)
				if world.BlockName(st) != "minecraft:carrots" {
					continue
				}
				_, props, _ := world.BlockStateProperties(st)
				age, err := strconv.Atoi(props["age"])
				if err != nil || age < 0 {
					continue
				}
				var nextState uint16
				if age <= 0 {
					nextState = world.StateAir
					newAge = 0
				} else {
					newAge = age - 1
					nextState, _ = world.BlockStateIDByProperties("minecraft:carrots", map[string]string{
						"age": strconv.Itoa(newAge),
					})
				}
				cache.SetBlock(cx, cy, cz, nextState)
				s.broadcastMobBlockUpdate(dim, cx, cy, cz, nextState)
				rs := s.ensureRabbitState(entityID)
				cm := s.creakingRabbitMgr()
				cm.mu.Lock()
				rs.MoreCarrotTicks = 40
				cm.mu.Unlock()
				return true, newAge
			}
		}
	}
	return false, -1
}

// OnRabbitDamaged triggers a 60-tick panic sprint (`RabbitPanicSpeed`) when a
// rabbit takes damage.
func (s *Server) OnRabbitDamaged(entityID int32, _ *PlayerSession, _ int32) {
	if s == nil || entityID <= 0 {
		return
	}
	rs := s.ensureRabbitState(entityID)
	if rs == nil {
		return
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	rs.PanicTicks = 60
	cm.mu.Unlock()
}

// OnRabbitKilled cleans up RabbitState when a rabbit dies.
func (s *Server) OnRabbitKilled(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	delete(cm.rabbits, entityID)
	cm.mu.Unlock()
}

// RollRabbitDeathLoot rolls vanilla 26.1.2 `minecraft:rabbit` death loot:
//   - `0..1` (`+ 0..lootingLevel`) `minecraft:rabbit_hide`
//   - `0..1` (`+ 0..lootingLevel`) `minecraft:rabbit` (`minecraft:cooked_rabbit` if `onFire`)
//   - `10%` (`+ 3% * lootingLevel`) `1x` `minecraft:rabbit_foot`.
func RollRabbitDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	var out []world.ItemStack

	hideCount := int32(1)
	if rng != nil {
		hideCount = int32(rng.Intn(2)) // 0..1
		if lootingLevel > 0 {
			hideCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if hideCount > 0 {
		if hide := world.NewNamedItemStack(RabbitHideItemID, hideCount); !hide.IsEmpty() {
			out = append(out, hide)
		}
	}

	meatCount := int32(1)
	if rng != nil {
		meatCount = int32(rng.Intn(2)) // 0..1
		if lootingLevel > 0 {
			meatCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if meatCount > 0 {
		meatID := RawRabbitItemID
		if onFire {
			meatID = CookedRabbitItemID
		}
		if meat := world.NewNamedItemStack(meatID, meatCount); !meat.IsEmpty() {
			out = append(out, meat)
		}
	}

	footChance := 0.10 + 0.03*float64(lootingLevel)
	dropFoot := rng == nil || rng.Float64() < footChance
	if dropFoot {
		if foot := world.NewNamedItemStack(RabbitFootItemID, 1); !foot.IsEmpty() {
			out = append(out, foot)
		}
	}
	return out
}

// TickRabbits steps all live `minecraft:rabbit` entities by 1 server tick (20 TPS).
func (s *Server) TickRabbits(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	cm := s.creakingRabbitMgr()
	cm.mu.RLock()
	if len(cm.rabbits) == 0 {
		cm.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(cm.rabbits))
	for id := range cm.rabbits {
		ids = append(ids, id)
	}
	cm.mu.RUnlock()

	for _, id := range ids {
		s.tickSingleRabbit(id, rng)
	}
}

func (s *Server) tickSingleRabbit(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	rs, ok := cm.rabbits[entityID]
	if !ok || rs == nil || ent == nil {
		delete(cm.rabbits, entityID)
		cm.mu.Unlock()
		return
	}
	if rs.PanicTicks > 0 {
		rs.PanicTicks--
	}
	if rs.MoreCarrotTicks > 0 {
		rs.MoreCarrotTicks--
	}
	if rs.AttackCooldown > 0 {
		rs.AttackCooldown--
	}
	snap := *rs
	cm.mu.Unlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	feetY := int(math.Floor(ent.Y + 0.01))

	// 1. The Killer Bunny (`Variant == 99`) aggressively chases & attacks players and wolves!
	if snap.Variant == RabbitVariantEvil && s.Difficulty() != DifficultyPeaceful {
		var bestPlayer *PlayerSession
		bestDistSq := RabbitKillerRange*RabbitKillerRange + 1.0
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			pSnap := p.Snapshot()
			if world.NormalizeDimension(pSnap.Dimension) != dim ||
				pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
				continue
			}
			dx := pSnap.X - ent.X
			dy := pSnap.Y - ent.Y
			dz := pSnap.Z - ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= RabbitKillerRange*RabbitKillerRange && dSq < bestDistSq {
				bestDistSq = dSq
				bestPlayer = p
			}
		}
		if bestPlayer != nil {
			pSnap := bestPlayer.Snapshot()
			s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, RabbitPanicSpeed, 1.0)
			if bestDistSq <= 4.0 && snap.AttackCooldown <= 0 {
				cm.mu.Lock()
				if cur := cm.rabbits[entityID]; cur != nil {
					cur.AttackCooldown = 15
				}
				cm.mu.Unlock()
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundRabbitAttack, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
				s.AttackPlayerFromMob(entityID, MobTypeRabbit, ent.X, ent.Z, bestPlayer, KillerBunnyAttackDamage)
			}
			return
		}
	}

	// 2. Flee from hostile wolves (`minecraft:wolf`) or foxes (`minecraft:fox`) within 10 blocks!
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == entityID || other.EffectiveDimension() != dim {
			continue
		}
		onorm := canonicalResourceName(other.TypeName)
		if onorm != MobTypeWolf && onorm != MobTypeFox {
			continue
		}
		dx := ent.X - other.X
		dz := ent.Z - other.Z
		dist := math.Hypot(dx, dz)
		if dist <= RabbitFleeWolfRange && dist > 1e-4 {
			goalX := ent.X + (dx/dist)*4.0
			goalZ := ent.Z + (dz/dist)*4.0
			s.stepEntityTowardPoint(ent, cache, feetY, goalX, ent.Y, goalZ, RabbitFleeSpeed, 0.2)
			return
		}
	}

	// 3. Panic sprint when damaged (`PanicTicks > 0`).
	if snap.PanicTicks > 0 {
		ang := 0.5
		if rng != nil {
			ang = rng.Float64() * 2.0 * math.Pi
		}
		goalX := ent.X + math.Cos(ang)*3.0
		goalZ := ent.Z + math.Sin(ang)*3.0
		s.stepEntityTowardPoint(ent, cache, feetY, goalX, ent.Y, goalZ, RabbitPanicSpeed, 0.2)
		return
	}

	// 4. Check nearby players: follow if holding carrot/golden_carrot/dandelion (`Tempt`), otherwise flee!
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if world.NormalizeDimension(pSnap.Dimension) != dim || pSnap.GameMode == GameModeSpectator {
			continue
		}
		held := p.HeldItem()
		off := p.InventorySlot(OffHandContainerSlot)
		holdingFood := (!held.IsEmpty() && IsRabbitFoodItem(held.ResolvedID())) ||
			(!off.IsEmpty() && IsRabbitFoodItem(off.ResolvedID()))
		dx := pSnap.X - ent.X
		dz := pSnap.Z - ent.Z
		dist := math.Hypot(dx, dz)
		if holdingFood && dist <= RabbitTemptRange && dist > 1.5 {
			s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, RabbitTemptSpeed, 1.5)
			return
		}
		if !holdingFood && !p.IsSneaking() && pSnap.GameMode != GameModeCreative && dist <= RabbitFleePlayerRange && dist > 1e-4 {
			goalX := ent.X - (dx/dist)*4.0
			goalZ := ent.Z - (dz/dist)*4.0
			s.stepEntityTowardPoint(ent, cache, feetY, goalX, ent.Y, goalZ, RabbitFleeSpeed, 0.2)
			return
		}
	}

	// 5. Raid carrot crops when hungry (`MoreCarrotTicks == 0`).
	if snap.MoreCarrotTicks == 0 {
		s.TryRabbitRaidCarrotsAt(entityID)
	}
}
